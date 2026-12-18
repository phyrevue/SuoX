package sshpool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"suox/internal/core/auth"
	"suox/internal/core/store"
	"suox/internal/core/vfs"
)

type ManagedSession struct {
	Site            store.Site
	Client          *ssh.Client
	SFTP            *sftp.Client
	FS              *vfs.SftpFS
	HostPublicKey   ssh.PublicKey
	RemoteHashCmd   string // "sha256sum", "shasum", "openssl", or ""
	RsyncAvailable  bool
	TarAvailable    bool
	ExecSupported   bool
	cancelKeepalive context.CancelFunc
	hasher          *remoteHashBatcher
}

type Pool struct {
	mu           sync.RWMutex
	sessions     map[string]*ManagedSession
	connectLocks map[string]*sync.Mutex
	lastSecrets  map[string]string
	reconnCancel map[string]context.CancelFunc
	creds        *auth.CredentialStore
	knownHosts   *KnownHostsManager
	onDisconnect func(siteID string)
	onReconnect  func(siteID string)
}

func NewPool(creds *auth.CredentialStore, kh *KnownHostsManager) *Pool {
	return &Pool{
		sessions:     make(map[string]*ManagedSession),
		connectLocks: make(map[string]*sync.Mutex),
		lastSecrets:  make(map[string]string),
		reconnCancel: make(map[string]context.CancelFunc),
		creds:        creds,
		knownHosts:   kh,
	}
}

// siteLock serializes the whole check-dial-register sequence per site so concurrent
// Connect calls cannot leak the loser's connection and keepalive goroutine.
func (p *Pool) siteLock(siteID string) *sync.Mutex {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.connectLocks[siteID] == nil {
		p.connectLocks[siteID] = &sync.Mutex{}
	}
	return p.connectLocks[siteID]
}

func (p *Pool) SetOnDisconnect(fn func(siteID string)) {
	p.mu.Lock()
	p.onDisconnect = fn
	p.mu.Unlock()
}

func (p *Pool) SetOnReconnect(fn func(siteID string)) {
	p.mu.Lock()
	p.onReconnect = fn
	p.mu.Unlock()
}

func (p *Pool) KnownHosts() *KnownHostsManager {
	return p.knownHosts
}

func (p *Pool) buildClientConfig(site store.Site, secretOverride string) (*ssh.ClientConfig, []net.Conn, error) {
	var authMethods []ssh.AuthMethod
	var agentConns []net.Conn

	secret := secretOverride
	if secret == "" && p.creds != nil && p.creds.IsUnlocked() {
		if stored, err := p.creds.Get(site.ID); err == nil {
			secret = stored
		}
	}

	switch site.AuthType {
	case store.AuthPassword:
		if secret != "" {
			pwd := secret
			authMethods = append(authMethods,
				ssh.Password(pwd),
				ssh.KeyboardInteractive(func(user, instruction string, questions []string, echos []bool) ([]string, error) {
					answers := make([]string, len(questions))
					for i := range questions {
						// Only hidden prompts are treated as the password; echoed
						// challenges (OTP, tokens) cannot be answered blindly.
						if i < len(echos) && echos[i] {
							return nil, fmt.Errorf("interactive challenge %q requires manual input", questions[i])
						}
						answers[i] = pwd
					}
					return answers, nil
				}),
			)
		}
	case store.AuthKey:
		if site.KeyPath != "" {
			kp := site.KeyPath
			if strings.HasPrefix(kp, "~/") {
				if home, err := os.UserHomeDir(); err == nil {
					kp = filepath.Join(home, kp[2:])
				}
			}
			rawKey, err := os.ReadFile(kp)
			if err != nil {
				return nil, nil, fmt.Errorf("read private key %q: %w", kp, err)
			}
			var signer ssh.Signer
			if secret != "" {
				signer, err = ssh.ParsePrivateKeyWithPassphrase(rawKey, []byte(secret))
			} else {
				signer, err = ssh.ParsePrivateKey(rawKey)
			}
			if err != nil {
				return nil, nil, fmt.Errorf("parse private key: %w", err)
			}
			authMethods = append(authMethods, ssh.PublicKeys(signer))
		}
	case store.AuthAgent:
		if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
			if conn, err := net.Dial("unix", sock); err == nil {
				agentConns = append(agentConns, conn)
				ag := agent.NewClient(conn)
				authMethods = append(authMethods, ssh.PublicKeysCallback(ag.Signers))
			}
		}
	}

	// Also allow SSH agent as fallback if available.
	if site.AuthType != store.AuthAgent {
		if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
			if conn, err := net.Dial("unix", sock); err == nil {
				agentConns = append(agentConns, conn)
				ag := agent.NewClient(conn)
				authMethods = append(authMethods, ssh.PublicKeysCallback(ag.Signers))
			}
		}
	}

	if len(authMethods) == 0 {
		for _, c := range agentConns {
			_ = c.Close()
		}
		return nil, nil, errors.New("no valid SSH authentication credentials provided")
	}

	port := site.Port
	if port <= 0 {
		port = 22
	}

	return &ssh.ClientConfig{
		User:            site.Username,
		Auth:            authMethods,
		HostKeyCallback: p.knownHosts.HostKeyCallback(site.Host, port),
		Timeout:         12 * time.Second,
	}, agentConns, nil
}

// DialDedicated creates a brand-new, isolated *ssh.Client (never shared in the pool).
// Used by Phase 2 S2S transfer tasks so each task can register its own isolated virtual SSH Agent
// or run password S2S without competing for MaxSessions on the primary SFTP connection.
func (p *Pool) DialDedicated(ctx context.Context, site store.Site, secretOverride string) (*ssh.Client, error) {
	if secretOverride == "" {
		p.mu.RLock()
		secretOverride = p.lastSecrets[site.ID]
		p.mu.RUnlock()
	}
	client, _, err := p.dialDedicatedWithHostKey(ctx, site, secretOverride)
	return client, err
}

func (p *Pool) dialDedicatedWithHostKey(ctx context.Context, site store.Site, secretOverride string) (*ssh.Client, ssh.PublicKey, error) {
	cfg, agentConns, err := p.buildClientConfig(site, secretOverride)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		for _, c := range agentConns {
			_ = c.Close()
		}
	}()
	var capturedKey ssh.PublicKey
	baseCB := cfg.HostKeyCallback
	cfg.HostKeyCallback = func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		if err := baseCB(hostname, remote, key); err != nil {
			return err
		}
		capturedKey = key
		return nil
	}

	port := site.Port
	if port <= 0 {
		port = 22
	}
	addr := net.JoinHostPort(site.Host, fmt.Sprintf("%d", port))
	dialer := &net.Dialer{Timeout: 12 * time.Second, KeepAlive: 15 * time.Second}
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("tcp dial %s: %w", addr, err)
	}
	c, chans, reqs, err := ssh.NewClientConn(rawConn, addr, cfg)
	if err != nil {
		_ = rawConn.Close()
		return nil, nil, err
	}
	return ssh.NewClient(c, chans, reqs), capturedKey, nil
}

func (p *Pool) Connect(ctx context.Context, site store.Site, secretOverride string) (*ManagedSession, error) {
	lock := p.siteLock(site.ID)
	lock.Lock()
	defer lock.Unlock()

	p.mu.RLock()
	existing, ok := p.sessions[site.ID]
	p.mu.RUnlock()
	if ok {
		// Verify both the SSH transport and SFTP subsystem are actually responding
		// before reusing a cached session (catches silent NAT drops or wedged sftp-server).
		if existing.FS != nil {
			probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			err := existing.FS.CheckAlive(probeCtx)
			cancel()
			if err == nil {
				return existing, nil
			}
			p.mu.Lock()
			if cur, still := p.sessions[site.ID]; still && cur == existing {
				delete(p.sessions, site.ID)
			}
			p.mu.Unlock()
			p.closeSession(existing)
		} else {
			return existing, nil
		}
	}

	return p.dialAndRegisterLocked(ctx, site, secretOverride)
}

// Reconnect establishes a fresh session for site when disconnected, or replaces
// a dead session matching stale. It is serialized per site so concurrent refreshes
// dial only once. The boolean return reports whether this call created a new session.
func (p *Pool) Reconnect(ctx context.Context, site store.Site, stale *ManagedSession) (*ManagedSession, bool, error) {
	lock := p.siteLock(site.ID)
	lock.Lock()
	defer lock.Unlock()

	p.mu.Lock()
	existing, ok := p.sessions[site.ID]
	if ok && existing != stale {
		p.mu.Unlock()
		return existing, false, nil
	}
	var toClose *ManagedSession
	if ok && existing == stale {
		delete(p.sessions, site.ID)
		toClose = existing
	}
	secretOverride := p.lastSecrets[site.ID]
	dcb := p.onDisconnect
	p.mu.Unlock()

	if toClose != nil {
		if dcb != nil {
			dcb(site.ID)
		}
		p.closeSession(toClose)
	}

	sess, err := p.dialAndRegisterLocked(ctx, site, secretOverride)
	if err != nil {
		return nil, false, err
	}
	return sess, true, nil
}

func (p *Pool) dialAndRegisterLocked(ctx context.Context, site store.Site, secretOverride string) (*ManagedSession, error) {
	if secretOverride == "" {
		p.mu.RLock()
		secretOverride = p.lastSecrets[site.ID]
		p.mu.RUnlock()
	}

	client, hostPubKey, err := p.dialDedicatedWithHostKey(ctx, site, secretOverride)
	if err != nil {
		return nil, err
	}

	sftpClient, err := sftp.NewClient(
		client,
		sftp.UseConcurrentReads(true),
		sftp.UseConcurrentWrites(true),
		sftp.MaxConcurrentRequestsPerFile(64),
		sftp.MaxPacket(32768),
	)
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("open sftp subsystem: %w", err)
	}

	// Probe SSH Exec, remote SHA-256 tool, rsync, and tar availability without breaking SFTP-only accounts.
	execOK, hashCmd, rsyncOK, tarOK := probeRemoteCapabilities(ctx, client)
	var hashFn vfs.RemoteHashFunc
	var hasher *remoteHashBatcher
	if execOK && hashCmd != "" {
		hasher = newRemoteHashBatcher(client, hashCmd)
		hashFn = hasher.Hash
	}

	// Best-effort background cleanup of any expired SuoX ephemeral keys on reconnect.
	if execOK && site.AllowS2SEphemeralKey {
		go func(c *ssh.Client) {
			cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = auth.CleanupExpiredEphemeralKeys(cctx, c, time.Now().Unix())
		}(client)
	}

	keepCtx, cancelKeep := context.WithCancel(context.Background())
	sftpFS := vfs.NewSftpFS(site.ID, sftpClient, hashFn)
	if hostPubKey != nil {
		sftpFS.SetNamespace(ssh.FingerprintSHA256(hostPubKey) + "\x00" + site.Username)
	}
	if execOK {
		sftpFS.SetRemoteFileIDFunc(func(rctx context.Context, remotePath string) (string, error) {
			return runRemoteFileID(rctx, client, remotePath)
		})
		sftpFS.SetRemoteRemoveFunc(func(rctx context.Context, remotePath string) error {
			return runRemoteRemove(rctx, client, remotePath)
		})
	}
	if hashFn != nil {
		sftpFS.SetRemoteCopyFunc(func(rctx context.Context, source, stage string) error {
			return runRemoteCopy(rctx, client, source, stage)
		})
	}
	if execOK && tarOK && (hashCmd == "sha256sum" || hashCmd == "shasum") {
		sftpFS.SetRemoteBundleDownloadFunc(func(rctx context.Context, remotePaths []string) (io.ReadCloser, error) {
			return openSSHBundleDownload(rctx, client, hashCmd, remotePaths)
		})
		sftpFS.SetRemoteBundleUploadFunc(func(rctx context.Context, remoteDir, conflictPolicy string) (io.WriteCloser, io.ReadCloser, func() error, error) {
			return openSSHBundleUpload(rctx, client, hashCmd, remoteDir, conflictPolicy)
		})
	}
	sess := &ManagedSession{
		Site:            site,
		Client:          client,
		SFTP:            sftpClient,
		FS:              sftpFS,
		HostPublicKey:   hostPubKey,
		RemoteHashCmd:   hashCmd,
		RsyncAvailable:  rsyncOK,
		TarAvailable:    tarOK,
		ExecSupported:   execOK,
		cancelKeepalive: cancelKeep,
		hasher:          hasher,
	}

	go p.keepaliveLoop(keepCtx, site, secretOverride, sess)

	p.mu.Lock()
	if cancelReconn, ok := p.reconnCancel[site.ID]; ok {
		cancelReconn()
		delete(p.reconnCancel, site.ID)
	}
	if secretOverride != "" {
		p.lastSecrets[site.ID] = secretOverride
	}
	p.sessions[site.ID] = sess
	p.mu.Unlock()
	return sess, nil
}

func (p *Pool) Get(siteID string) (*ManagedSession, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	s, ok := p.sessions[siteID]
	return s, ok
}

func (p *Pool) Disconnect(siteID string) {
	lock := p.siteLock(siteID)
	lock.Lock()
	defer lock.Unlock()
	p.mu.Lock()
	sess, ok := p.sessions[siteID]
	if ok {
		delete(p.sessions, siteID)
	}
	delete(p.lastSecrets, siteID)
	if cancelReconn, hasReconn := p.reconnCancel[siteID]; hasReconn {
		cancelReconn()
		delete(p.reconnCancel, siteID)
	}
	p.mu.Unlock()
	if ok {
		p.closeSession(sess)
	}
}

func (p *Pool) closeSession(sess *ManagedSession) {
	if sess.cancelKeepalive != nil {
		sess.cancelKeepalive()
	}
	if sess.hasher != nil {
		sess.hasher.Close()
	}
	_ = sess.SFTP.Close()
	_ = sess.Client.Close()
}

// disconnectIfCurrent drops the session only when it is still the registered one,
// so a dying keepalive can never kill a newer manually-established session.
func (p *Pool) disconnectIfCurrent(siteID string, sess *ManagedSession) bool {
	p.mu.Lock()
	cur, ok := p.sessions[siteID]
	if !ok || cur != sess {
		p.mu.Unlock()
		return false
	}
	delete(p.sessions, siteID)
	p.mu.Unlock()
	p.closeSession(sess)
	return true
}

func (p *Pool) CloseAll() {
	p.mu.Lock()
	all := make([]*ManagedSession, 0, len(p.sessions))
	for id, sess := range p.sessions {
		all = append(all, sess)
		delete(p.sessions, id)
	}
	for id, cancel := range p.reconnCancel {
		cancel()
		delete(p.reconnCancel, id)
	}
	clear(p.lastSecrets)
	p.mu.Unlock()
	for _, sess := range all {
		if sess.cancelKeepalive != nil {
			sess.cancelKeepalive()
		}
		if sess.hasher != nil {
			sess.hasher.Close()
		}
		_ = sess.SFTP.Close()
		_ = sess.Client.Close()
	}
}

func (p *Pool) keepaliveLoop(ctx context.Context, site store.Site, secretOverride string, sess *ManagedSession) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	missed := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := sendKeepalive(sess.Client, 8*time.Second); err != nil {
				missed++
				if missed >= 2 {
					// Notify queue to suspend active tasks before dropping dead session & reconnecting.
					p.mu.RLock()
					dcb := p.onDisconnect
					p.mu.RUnlock()
					if dcb != nil {
						dcb(site.ID)
					}
					if p.disconnectIfCurrent(site.ID, sess) {
						reconnCtx, cancel := context.WithCancel(context.Background())
						p.mu.Lock()
						if prev, exists := p.reconnCancel[site.ID]; exists {
							prev()
						}
						p.reconnCancel[site.ID] = cancel
						p.mu.Unlock()
						go p.autoReconnect(reconnCtx, site, secretOverride)
					}
					return
				}
			} else {
				missed = 0
			}
		}
	}
}

// sendKeepalive bounds the global request so a black-holed TCP connection is
// detected instead of blocking the keepalive loop forever.
func sendKeepalive(client *ssh.Client, timeout time.Duration) error {
	done := make(chan error, 1)
	go func() {
		_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
		done <- err
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return errors.New("keepalive request timed out")
	}
}

func (p *Pool) autoReconnect(ctx context.Context, site store.Site, secretOverride string) {
	defer func() {
		p.mu.Lock()
		delete(p.reconnCancel, site.ID)
		p.mu.Unlock()
	}()
	backoffs := []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}
	for _, wait := range backoffs {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		// Abort if user already manually reconnected.
		if _, ok := p.Get(site.ID); ok {
			return
		}
		rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_, err := p.Connect(rctx, site, secretOverride)
		cancel()
		if err == nil {
			p.mu.RLock()
			cb := p.onReconnect
			p.mu.RUnlock()
			if cb != nil {
				cb(site.ID)
			}
			return
		}
		var hkErr *HostKeyError
		if errors.As(err, &hkErr) {
			return
		}
	}
}

// IsConnectionLostError reports whether err indicates a dropped SSH/SFTP
// transport rather than a normal remote filesystem error (e.g. not found or permission denied).
func IsConnectionLostError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) ||
		errors.Is(err, vfs.ErrNotFound) ||
		errors.Is(err, vfs.ErrPermission) ||
		errors.Is(err, vfs.ErrAlreadyExists) ||
		errors.Is(err, vfs.ErrUnsupported) {
		return false
	}
	if errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, vfs.ErrConnectionTimeout) ||
		errors.Is(err, sftp.ErrSSHFxConnectionLost) ||
		errors.Is(err, sftp.ErrSSHFxNoConnection) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ETIMEDOUT) ||
		errors.Is(err, syscall.ECONNABORTED) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"connection lost",
		"broken pipe",
		"connection reset",
		"use of closed",
		"channel closed",
		"ssh: disconnect",
		"unexpected eof",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func runExecOutputWithStdin(ctx context.Context, client *ssh.Client, cmd string, stdin string) (string, error) {
	sess, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()

	var stdout bytes.Buffer
	sess.Stdout = &stdout
	if stdin != "" {
		sess.Stdin = strings.NewReader(stdin)
	}

	done := make(chan error, 1)
	go func() {
		done <- sess.Run(cmd)
	}()

	select {
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGTERM)
		_ = sess.Close()
		return "", ctx.Err()
	case err := <-done:
		return strings.TrimSpace(stdout.String()), err
	}
}

func runExecOutput(ctx context.Context, client *ssh.Client, cmd string) (string, error) {
	return runExecOutputWithStdin(ctx, client, cmd, "")
}

// CapabilityProbeCommand is a zero-backslash, zero-inner-single-quote `/bin/sh -c` command
// that works identically under sh, bash, zsh, dash, AND fish login shells.
const CapabilityProbeCommand = `/bin/sh -c 'h=none; if command -v sha256sum >/dev/null 2>&1; then h=sha256sum; elif command -v shasum >/dev/null 2>&1; then h=shasum; elif command -v openssl >/dev/null 2>&1; then h=openssl; fi; r=0; if command -v rsync >/dev/null 2>&1; then r=1; fi; t=0; if command -v tar >/dev/null 2>&1; then t=1; fi; echo "$h $r $t"'`

func probeRemoteCapabilities(ctx context.Context, client *ssh.Client) (execOK bool, hashCmd string, rsyncOK bool, tarOK bool) {
	pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	out, err := runExecOutput(pctx, client, CapabilityProbeCommand)
	if err != nil {
		return false, "", false, false
	}
	fields := strings.Fields(out)
	if len(fields) < 2 {
		return false, "", false, false
	}
	switch fields[0] {
	case "sha256sum", "shasum", "openssl":
		hashCmd = fields[0]
	}
	if len(fields) >= 3 {
		tarOK = fields[2] == "1"
	}
	return true, hashCmd, fields[1] == "1", tarOK
}

func runRemoteSHA256(ctx context.Context, client *ssh.Client, tool, remotePath string) (string, error) {
	// Read the entire path from stdin, preserving any trailing newlines, then hash
	// via redirection so hash tools never escape or echo the filename.
	var digestCommand string
	switch tool {
	case "sha256sum":
		digestCommand = "sha256sum"
	case "shasum":
		digestCommand = "shasum -a 256"
	case "openssl":
		digestCommand = "openssl dgst -sha256 -r"
	default:
		return "", errors.New("unsupported remote hash tool")
	}
	cmd := `/bin/sh -c 'p=$(cat; printf .); p=${p%.}; ` + digestCommand + ` < "$p"'`
	out, err := runExecOutputWithStdin(ctx, client, cmd, remotePath)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(out)
	if len(fields) == 0 || len(fields[0]) != 64 {
		return "", fmt.Errorf("unexpected sha256 output: %q", out)
	}
	return strings.ToLower(fields[0]), nil
}

func runRemoteFileID(ctx context.Context, client *ssh.Client, remotePath string) (string, error) {
	cmd := `/bin/sh -c 'p=$(cat; printf .); p=${p%.}; stat -L -c "%d:%i" -- "$p" 2>/dev/null || stat -L -f "%d:%i" -- "$p" 2>/dev/null'`
	out, err := runExecOutputWithStdin(ctx, client, cmd, remotePath)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func runRemoteCopy(ctx context.Context, client *ssh.Client, source, stage string) error {
	// Send paths as POSIX printf escapes over stdin so quotes, backslashes and
	// newlines in filenames never become part of a login-shell command.
	var paths strings.Builder
	for _, name := range []string{source, stage} {
		for i := 0; i < len(name); i++ {
			fmt.Fprintf(&paths, `\0%03o`, name[i])
		}
		paths.WriteByte('\n')
	}
	// Prefer CoW reflinks when supported by the remote filesystem, falling back
	// transparently to POSIX cp -p on older cp implementations or non-CoW mounts.
	const cmd = `/bin/sh -c 'IFS= read -r src && IFS= read -r dst || exit 1; src=$(printf "%b." "$src"); dst=$(printf "%b." "$dst"); src=${src%.}; dst=${dst%.}; cp --reflink=auto -p -- "$src" "$dst" 2>/dev/null || exec cp -p -- "$src" "$dst"'`
	_, err := runExecOutputWithStdin(ctx, client, cmd, paths.String())
	return err
}

func validateRemoteRemovePath(remotePath string) (string, error) {
	if remotePath == "" {
		return "", errors.New("refuse to remove empty path")
	}
	cleaned := path.Clean(remotePath)
	if cleaned == "/" || cleaned == "." || cleaned == ".." || !strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("refuse to recursively remove unsafe path %q", remotePath)
	}
	return cleaned, nil
}

func runRemoteRemove(ctx context.Context, client *ssh.Client, remotePath string) error {
	cleaned, err := validateRemoteRemovePath(remotePath)
	if err != nil {
		return err
	}
	// Pass the path via stdin so quotes, spaces, backslashes, or newlines in filenames
	// never touch the login shell parser. POSIX rm -rf -- without a trailing slash removes
	// symlinks themselves without following them.
	const cmd = `/bin/sh -c 'p=$(cat; printf .); p=${p%.}; [ -n "$p" ] && [ "$p" != "/" ] || exit 2; exec rm -rf -- "$p"'`
	_, err = runExecOutputWithStdin(ctx, client, cmd, cleaned)
	return err
}
