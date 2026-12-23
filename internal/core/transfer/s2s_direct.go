package transfer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"suox/internal/core/auth"
	sshpool "suox/internal/core/ssh"
	"suox/internal/core/store"
	"suox/internal/core/vfs"
)

// RsyncProgress represents a parsed progress line from `rsync --info=progress2`.
type RsyncProgress struct {
	TransferredBytes int64
	Percent          int
	BytesPerSec      int64
	ETA              string
}

var (
	rsyncProgRe = regexp.MustCompile(`(?i)^\s*([0-9][0-9,\.]*[BKMGT]?)\s+(\d+)%\s+([0-9\.]+)([BKMGT]?B?/s)\s+([0-9:]+)`)
)

// ParseRsyncProgress2Line parses a single `\r`-delimited status line from `rsync --info=progress2`.
func ParseRsyncProgress2Line(line string) (RsyncProgress, bool) {
	m := rsyncProgRe.FindStringSubmatch(line)
	if len(m) < 6 {
		return RsyncProgress{}, false
	}
	bytesVal := parseHumanBytes(m[1])
	pct, _ := strconv.Atoi(m[2])
	rateFloat, _ := strconv.ParseFloat(m[3], 64)
	bps := scaleRateUnit(rateFloat, m[4])
	return RsyncProgress{
		TransferredBytes: bytesVal,
		Percent:          pct,
		BytesPerSec:      bps,
		ETA:              m[5],
	}, true
}

func parseHumanBytes(s string) int64 {
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", "")
	if s == "" {
		return 0
	}
	last := s[len(s)-1]
	mult := float64(1)
	switch last {
	case 'B':
		s = s[:len(s)-1]
	case 'K':
		mult = 1000
		s = s[:len(s)-1]
	case 'M':
		mult = 1000 * 1000
		s = s[:len(s)-1]
	case 'G':
		mult = 1000 * 1000 * 1000
		s = s[:len(s)-1]
	case 'T':
		mult = 1000 * 1000 * 1000 * 1000
		s = s[:len(s)-1]
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return int64(v * mult)
}

func scaleRateUnit(val float64, unit string) int64 {
	switch strings.ToLower(unit) {
	case "b/s":
		return int64(val)
	case "kb/s":
		return int64(val * 1000)
	case "mb/s":
		return int64(val * 1000 * 1000)
	case "gb/s":
		return int64(val * 1000 * 1000 * 1000)
	case "tb/s":
		return int64(val * 1000 * 1000 * 1000 * 1000)
	default:
		return int64(val)
	}
}

type RsyncCommandSpec struct {
	Mode              store.RouteMode // RouteS2SPush or RouteS2SPull
	RemoteUser        string
	RemoteHost        string
	RemotePort        int
	DialIP            netip.Addr // Optional alternate address. The peer identity and host key stay pinned.
	TmpKnownHostsPath string
	ControlPath       string // The socket of an already authenticated task SSH connection.
	VerifyWithRsync   bool   // Run transfer verification even if a completed staging file has matching metadata.
	PartialDirName    string
	SrcPath           string
	StageDstPath      string
}

// BuildRsyncCommand constructs a strictly POSIX-quoted, PID-reporting rsync command that writes
// ONLY to the application's exclusive staging path (never directly overwriting the official target).
// Uses `--partial --partial-dir` WITHOUT `--append-verify` (which conflicts with `--partial-dir`).
func BuildRsyncCommand(spec RsyncCommandSpec) string {
	port := spec.RemotePort
	if port <= 0 {
		port = 22
	}
	// Note: rsync tokenizes `-e` on whitespace without invoking a shell, so UserKnownHostsFile
	// must NOT be wrapped in nested quotes (TmpKnownHostsPath is strictly `/tmp/.tuu-kh-<mktemp>/known_hosts`).
	// `-F /dev/null` isolates S2S ssh from unpredictable remote ~/.ssh/config or /etc/ssh/ssh_config overrides.
	// When RemoteUser contains '@' (e.g. HPC gateway users like "researcher@cluster-a"), pass it via `-l`
	// so older rsync builds never misparse double '@' in hostspecs.
	useExplicitUserFlag := strings.Contains(spec.RemoteUser, "@") && !strings.ContainsAny(spec.RemoteUser, " \t\r\n")
	sshCmd := fmt.Sprintf(
		"ssh -F /dev/null -p %d -o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile=%s",
		port,
		spec.TmpKnownHostsPath,
	)
	if useExplicitUserFlag {
		sshCmd += " -l " + spec.RemoteUser
	}
	if spec.DialIP.IsValid() {
		sshCmd += " -o HostName=" + spec.DialIP.String() + " -o HostKeyAlias=" + s2sPeerAlias +
			" -o GlobalKnownHostsFile=/dev/null -o CheckHostIP=no -o UpdateHostKeys=no"
	}
	preflight := `if [ -z "${SSH_AUTH_SOCK:-}" ]; then echo "SSH agent forwarding unavailable on initiator (SSH_AUTH_SOCK empty; remote sshd/gateway may disable AllowAgentForwarding)" >&2; exit 254; fi; `
	if spec.ControlPath != "" {
		// OpenSSH attempts the mux socket before any connection. An absent socket
		// must fail instead of allowing a new connection or another password prompt.
		sshCmd = "ssh -F /dev/null -S " + spec.ControlPath + " -o BatchMode=yes -o ControlMaster=no -o ProxyCommand=false"
		preflight = ""
	}

	remoteTarget := func(p string) string {
		if spec.ControlPath != "" {
			return vfs.ShellQuote(s2sPeerAlias + ":" + p)
		}
		if useExplicitUserFlag {
			return vfs.ShellQuote(fmt.Sprintf("%s:%s", spec.RemoteHost, p))
		}
		return vfs.ShellQuote(fmt.Sprintf("%s@%s:%s", spec.RemoteUser, spec.RemoteHost, p))
	}

	var srcArg, dstArg string
	if spec.Mode == store.RouteS2SPush {
		// Initiator is A (source); remote peer is B (destination).
		srcArg = vfs.ShellQuote(spec.SrcPath)
		dstArg = remoteTarget(spec.StageDstPath)
	} else {
		// Initiator is B (destination); remote peer is A (source).
		srcArg = remoteTarget(spec.SrcPath)
		dstArg = vfs.ShellQuote(spec.StageDstPath)
	}

	verifyFlags := ""
	if spec.VerifyWithRsync {
		verifyFlags = " --ignore-times"
	}
	// Stat intentionally follows source symlinks so the transfer metadata and
	// integrity checks describe the file content users see in the pane.  Make
	// rsync follow the same symlink instead of copying a relative link whose
	// target would be resolved from the destination staging directory.
	return fmt.Sprintf(
		`echo "$$"; %sexport LC_ALL=C; exec rsync -a -L -s%s --partial --partial-dir=%s --info=progress2 -e %s -- %s %s`,
		preflight,
		verifyFlags,
		vfs.ShellQuote(spec.PartialDirName),
		vfs.ShellQuote(sshCmd),
		srcArg,
		dstArg,
	)
}

// S2STransport abstracts an active S2S direct-transfer session (enables full unit testing without live SSH hosts).
type S2STransport interface {
	Mode() store.RouteMode
	TransferFile(ctx context.Context, item store.TransferItem, stageDstPath, partialDirName string, onProgress func(RsyncProgress)) error
	Close() error
}

// LiveS2SSession owns one task-dedicated SSH connection, one isolated in-memory virtual Agent,
// one time-limited restricted authorized_keys entry on the passive peer, and one strict temporary known_hosts file.
// It is reused across all files of a single directory task and torn down cleanly on completion or fallback.
type LiveS2SSession struct {
	taskID             string
	mode               store.RouteMode
	activeSess         *sshpool.ManagedSession
	passiveSess        *sshpool.ManagedSession
	dedicatedClient    *ssh.Client
	ephemeralAgent     *auth.EphemeralAgent
	ephemeralTag       string
	authorizedKeysPath string // empty => $HOME/.ssh/authorized_keys
	tmpKnownHosts      string
	tmpKnownHostsDir   string
	dialIPMu           sync.Mutex
	dialIP             netip.Addr
	closeOnce          sync.Once
}

// OpenLiveS2SSession establishes an isolated S2S direct-transfer session for one task.
func OpenLiveS2SSession(
	ctx context.Context,
	taskID string,
	mode store.RouteMode,
	pool *sshpool.Pool,
	srcSess, dstSess *sshpool.ManagedSession,
) (*LiveS2SSession, error) {
	return OpenLiveS2SSessionWithAuthKeys(ctx, taskID, mode, pool, srcSess, dstSess, "")
}

// OpenLiveS2SSessionWithAuthKeys allows tests to point authorized_keys at an isolated temp path.
func OpenLiveS2SSessionWithAuthKeys(
	ctx context.Context,
	taskID string,
	mode store.RouteMode,
	pool *sshpool.Pool,
	srcSess, dstSess *sshpool.ManagedSession,
	authorizedKeysPath string,
) (*LiveS2SSession, error) {
	if mode != store.RouteS2SPush && mode != store.RouteS2SPull {
		return nil, fmt.Errorf("invalid S2S mode %q", mode)
	}
	activeSess := srcSess
	passiveSess := dstSess
	if mode == store.RouteS2SPull {
		activeSess = dstSess
		passiveSess = srcSess
	}
	if passiveSess.HostPublicKey == nil {
		return nil, errors.New("passive peer verified host public key unavailable")
	}
	if !passiveSess.Site.AllowS2SEphemeralKey {
		return nil, fmt.Errorf("passive site %q does not allow S2S ephemeral keys", passiveSess.Site.Name)
	}

	expiresAt := time.Now().UTC().Add(auth.DefaultEphemeralTTL)
	tag := auth.BuildEphemeralTag(taskID, expiresAt)

	ephemeralAgent, err := auth.NewEphemeralAgent(tag)
	if err != nil {
		return nil, err
	}

	passiveBanner := ""
	if passiveSess.Client != nil {
		passiveBanner = string(passiveSess.Client.ServerVersion())
	}
	authLine, err := auth.FormatRestrictedAuthorizedKeyForServer(ephemeralAgent.PublicKey(), tag, expiresAt, passiveBanner)
	if err != nil {
		ephemeralAgent.Destroy()
		return nil, err
	}

	// 1. Install time-limited, command-restricted ephemeral key on passive host.
	if err := auth.InstallEphemeralKeyAt(ctx, passiveSess.Client, authorizedKeysPath, authLine); err != nil {
		// Cancellation can arrive after the append but before the server replies.
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = auth.RemoveEphemeralKeyAt(cleanCtx, passiveSess.Client, authorizedKeysPath, tag)
		cancel()
		ephemeralAgent.Destroy()
		return nil, err
	}

	// 2. Dial a brand-new task-dedicated *ssh.Client on active host so ForwardToAgent never conflicts with concurrent tasks.
	dedicatedClient, err := pool.DialDedicated(ctx, activeSess.Site, "")
	if err != nil {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = auth.RemoveEphemeralKeyAt(cleanCtx, passiveSess.Client, authorizedKeysPath, tag)
		cancel()
		ephemeralAgent.Destroy()
		return nil, fmt.Errorf("dial dedicated SSH connection for S2S task: %w", err)
	}

	if err := ephemeralAgent.AttachToDedicatedClient(dedicatedClient); err != nil {
		_ = dedicatedClient.Close()
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = auth.RemoveEphemeralKeyAt(cleanCtx, passiveSess.Client, authorizedKeysPath, tag)
		cancel()
		ephemeralAgent.Destroy()
		return nil, fmt.Errorf("attach isolated virtual agent: %w", err)
	}

	// 3. Write strict OpenSSH known_hosts entry on active host (full hostname/port + verified host public key).
	passivePort := passiveSess.Site.Port
	if passivePort <= 0 {
		passivePort = 22
	}
	knownHosts := sshpool.FormatKnownHostLine(passiveSess.Site.Host, passivePort, passiveSess.HostPublicKey) + "\n" +
		sshpool.FormatKnownHostLine(s2sPeerAlias, 22, passiveSess.HostPublicKey) + "\n"
	// A private mktemp directory plus noclobber writes keeps a hostile /tmp from
	// pre-creating or symlink-planting the known_hosts file we are about to trust.
	khDir, err := createRemoteKnownHostsDir(ctx, activeSess.Client)
	if err != nil {
		_ = dedicatedClient.Close()
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = auth.RemoveEphemeralKeyAt(cleanCtx, passiveSess.Client, authorizedKeysPath, tag)
		cancel()
		ephemeralAgent.Destroy()
		return nil, fmt.Errorf("create temporary known_hosts dir on initiator: %w", err)
	}
	tmpKHPath := khDir + "/known_hosts"
	if err := writeRemoteTempFile(ctx, activeSess.Client, tmpKHPath, knownHosts); err != nil {
		_ = dedicatedClient.Close()
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = auth.RemoveEphemeralKeyAt(cleanCtx, passiveSess.Client, authorizedKeysPath, tag)
		cancel()
		_ = runSimpleExec(cleanCtx, activeSess.Client, removeRemoteTempDirCommand(khDir))
		ephemeralAgent.Destroy()
		return nil, fmt.Errorf("write temporary known_hosts on initiator: %w", err)
	}

	return &LiveS2SSession{
		taskID:             taskID,
		mode:               mode,
		activeSess:         activeSess,
		passiveSess:        passiveSess,
		dedicatedClient:    dedicatedClient,
		ephemeralAgent:     ephemeralAgent,
		ephemeralTag:       tag,
		authorizedKeysPath: authorizedKeysPath,
		tmpKnownHosts:      tmpKHPath,
		tmpKnownHostsDir:   khDir,
	}, nil
}

func (s *LiveS2SSession) Mode() store.RouteMode {
	return s.mode
}

func (s *LiveS2SSession) TransferFile(
	ctx context.Context,
	item store.TransferItem,
	stageDstPath, partialDirName string,
	onProgress func(RsyncProgress),
) error {
	s.dialIPMu.Lock()
	ip := s.dialIP
	s.dialIPMu.Unlock()
	spec := RsyncCommandSpec{
		Mode:              s.mode,
		RemoteUser:        s.passiveSess.Site.Username,
		RemoteHost:        s.passiveSess.Site.Host,
		RemotePort:        s.passiveSess.Site.Port,
		DialIP:            ip,
		TmpKnownHostsPath: s.tmpKnownHosts,
		PartialDirName:    partialDirName,
		SrcPath:           item.SrcPath,
		StageDstPath:      stageDstPath,
		VerifyWithRsync:   item.SourceSampleHash == rsyncSourceSnapshot,
	}
	err := transferRemoteRsync(ctx, s.dedicatedClient, s.activeSess.Client, spec, onProgress)
	if !errors.Is(err, errS2SRemoteDNS) || spec.DialIP.IsValid() || !isS2SHostname(spec.RemoteHost) {
		return err
	}
	ip = resolveS2SPeerIP(ctx, s.activeSess, s.passiveSess)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !ip.IsValid() {
		return fmt.Errorf("%w and no reachable IP was found", errS2SRemoteDNS)
	}
	spec.DialIP = ip
	if err := transferRemoteRsync(ctx, s.dedicatedClient, s.activeSess.Client, spec, onProgress); err != nil {
		return err
	}
	s.dialIPMu.Lock()
	s.dialIP = ip
	s.dialIPMu.Unlock()
	return nil
}

var errS2SKeyAuthentication = errors.New("temporary SSH key authentication unavailable")

func transferRemoteRsync(ctx context.Context, client, controlClient *ssh.Client, spec RsyncCommandSpec, onProgress func(RsyncProgress)) error {
	sess, err := client.NewSession()
	if err != nil {
		return fmt.Errorf("open dedicated exec session: %w", err)
	}
	defer sess.Close()

	if spec.ControlPath == "" {
		if err := agent.RequestAgentForwarding(sess); err != nil {
			return fmt.Errorf("%w: request agent forwarding: %v", errS2SKeyAuthentication, err)
		}
	}

	stdoutPipe, err := sess.StdoutPipe()
	if err != nil {
		return err
	}
	var stderrBuf bytes.Buffer
	if spec.ControlPath == "" {
		sess.Stderr = &stderrBuf
	}
	cmd := BuildRsyncCommand(spec)

	// Feed the POSIX script to `/bin/sh -s` over stdin so execution is 100% independent of the remote user's
	// login shell (works identically under sh, bash, zsh, dash, AND fish!).
	sess.Stdin = strings.NewReader(cmd + "\n")
	if err := sess.Start("/bin/sh -s"); err != nil {
		return fmt.Errorf("start remote rsync: %w", err)
	}

	var pidMu sync.Mutex
	remotePID := 0
	sawProgress := false
	parseDone := make(chan struct{})
	go func() {
		defer close(parseDone)
		br := bufio.NewReader(stdoutPipe)
		firstLine, err := br.ReadString('\n')
		if err == nil {
			if p, perr := strconv.Atoi(strings.TrimSpace(firstLine)); perr == nil && p > 0 {
				pidMu.Lock()
				remotePID = p
				pidMu.Unlock()
			}
		}
		var lineBuf bytes.Buffer
		buf := make([]byte, 4096)
		for {
			n, rerr := br.Read(buf)
			for i := 0; i < n; i++ {
				b := buf[i]
				if b == '\r' || b == '\n' {
					if lineBuf.Len() > 0 {
						if prog, ok := ParseRsyncProgress2Line(lineBuf.String()); ok {
							sawProgress = true
							if onProgress != nil {
								onProgress(prog)
							}
						}
						lineBuf.Reset()
					}
				} else {
					lineBuf.WriteByte(b)
				}
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					return
				}
				return
			}
		}
	}()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- sess.Wait()
	}()

	select {
	case <-ctx.Done():
		pidMu.Lock()
		pid := remotePID
		pidMu.Unlock()
		if pid > 0 {
			killCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = runSimpleExec(killCtx, controlClient, fmt.Sprintf(`/bin/sh -c 'kill -TERM "$1" 2>/dev/null || true' _ %d`, pid))
			cancel()
		}
		_ = sess.Close()
		<-parseDone
		return ctx.Err()
	case err := <-waitCh:
		<-parseDone
		if err != nil {
			if spec.ControlPath != "" {
				return fmt.Errorf("remote rsync over password SSH failed: %w", err)
			}
			stderr := strings.TrimSpace(stderrBuf.String())
			if !sawProgress && strings.Contains(stderr, sshDNSError) {
				return fmt.Errorf("%w: %s", errS2SRemoteDNS, spec.RemoteHost)
			}
			if strings.Contains(stderr, "Permission denied (") || strings.Contains(stderr, "SSH agent forwarding unavailable") {
				return fmt.Errorf("%w: %v (%s)", errS2SKeyAuthentication, err, stderr)
			}
			return fmt.Errorf("remote rsync failed: %w (%s)", err, stderr)
		}
		return nil
	}
}

func (s *LiveS2SSession) Close() error {
	s.closeOnce.Do(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()

		if s.tmpKnownHostsDir != "" && s.activeSess != nil && s.activeSess.Client != nil {
			_ = runSimpleExec(cleanCtx, s.activeSess.Client, removeRemoteTempDirCommand(s.tmpKnownHostsDir))
		}
		if s.ephemeralTag != "" && s.passiveSess != nil && s.passiveSess.Client != nil {
			_ = auth.RemoveEphemeralKeyAt(cleanCtx, s.passiveSess.Client, s.authorizedKeysPath, s.ephemeralTag)
		}
		if s.dedicatedClient != nil {
			_ = s.dedicatedClient.Close()
		}
		if s.ephemeralAgent != nil {
			s.ephemeralAgent.Destroy()
		}
	})
	return nil
}

func writeRemoteTempFileCommand(path string) string {
	// set -C (noclobber) refuses any pre-existing entry, including symlink plants;
	// set -e stops before chmod can touch the planted target.
	return fmt.Sprintf(`/bin/sh -c 'set -eC; umask 077; cat > "$1"; chmod 600 "$1"' _ %s`, path)
}

func removeRemoteTempDirCommand(dir string) string {
	return fmt.Sprintf(`/bin/sh -c 'rm -rf -- "$1"' _ %s`, dir)
}

func createRemoteKnownHostsDir(ctx context.Context, client *ssh.Client) (string, error) {
	sess, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()
	var out bytes.Buffer
	sess.Stdout = &out
	cmd := `/bin/sh -c 'umask 077; mktemp -d /tmp/.tuu-kh-XXXXXXXX'`
	done := make(chan error, 1)
	go func() { done <- sess.Run(cmd) }()
	select {
	case <-ctx.Done():
		_ = sess.Close()
		return "", ctx.Err()
	case err := <-done:
		if err != nil {
			return "", err
		}
	}
	dir := strings.TrimSpace(out.String())
	// The directory name travels into later shell commands; accept only mktemp's
	// own alphabet under our prefix so nothing else can be smuggled in.
	if !strings.HasPrefix(dir, "/tmp/.tuu-kh-") || strings.ContainsAny(dir, " \t\r\n'\"$`\\;*?[]{}()&|<>!") {
		return "", fmt.Errorf("unexpected mktemp output %q", dir)
	}
	return dir, nil
}

func writeRemoteTempFile(ctx context.Context, client *ssh.Client, path, content string) error {
	sess, err := client.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()
	sess.Stdin = strings.NewReader(content)
	cmd := writeRemoteTempFileCommand(path)
	done := make(chan error, 1)
	go func() { done <- sess.Run(cmd) }()
	select {
	case <-ctx.Done():
		_ = sess.Close()
		return ctx.Err()
	case err := <-done:
		return err
	}
}

func runSimpleExec(ctx context.Context, client *ssh.Client, cmd string) error {
	sess, err := client.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()
	done := make(chan error, 1)
	go func() { done <- sess.Run(cmd) }()
	select {
	case <-ctx.Done():
		_ = sess.Close()
		return ctx.Err()
	case err := <-done:
		return err
	}
}
