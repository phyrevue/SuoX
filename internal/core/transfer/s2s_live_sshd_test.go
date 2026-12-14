package transfer

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	sshpool "suox/internal/core/ssh"
	"suox/internal/core/store"
	"suox/internal/core/vfs"
)

// trustTestHostKey drives the real prompt-then-confirm flow required by TrustHostLine.
func trustTestHostKey(t *testing.T, kh *sshpool.KnownHostsManager, host string, port int, pub ssh.PublicKey) {
	t.Helper()
	cb := kh.HostKeyCallback(host, port)
	addr := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: port}
	err := cb(fmt.Sprintf("%s:%d", host, port), addr, pub)
	var hkErr *sshpool.HostKeyError
	if !errors.As(err, &hkErr) {
		t.Fatalf("expected untrusted host key prompt, got %v", err)
	}
	if err := kh.TrustHostLine(hkErr.KnownLine); err != nil {
		t.Fatal(err)
	}
}

// TestCapabilityProbeUnderBashShAndFish proves CapabilityProbeCommand returns `<hash> 1`
// under sh, bash, AND fish login shells (no Fish syntax errors causing false SFTP-only classification).
func TestCapabilityProbeUnderBashShAndFish(t *testing.T) {
	for _, shName := range []string{"sh", "bash", "fish"} {
		shBin, err := exec.LookPath(shName)
		if err != nil {
			continue
		}
		t.Run(shName, func(t *testing.T) {
			// Match SSH Exec behavior: read stdout only (stderr may contain fish read-only $HOME warnings in sandbox).
			out, err := exec.Command(shBin, "-c", sshpool.CapabilityProbeCommand).Output()
			if err != nil {
				t.Fatalf("%s capability probe failed: %v, out=%q", shName, err, string(out))
			}
			fields := strings.Fields(strings.TrimSpace(string(out)))
			if len(fields) != 3 || fields[0] == "none" || fields[1] != "1" || (fields[2] != "0" && fields[2] != "1") {
				t.Fatalf("unexpected capability probe output under %s: %q", shName, string(out))
			}
		})
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type isolatedSSHD struct {
	port       int
	authKeys   string
	hostPubKey ssh.PublicKey
	cmd        *exec.Cmd
}

func startIsolatedSSHD(t *testing.T, dir string, bootstrapPubKey ssh.PublicKey) *isolatedSSHD {
	t.Helper()
	sshdBin, err := exec.LookPath("sshd")
	if err != nil {
		t.Skip("sshd binary not available")
	}

	// Find sftp-server binary on Arch/CachyOS/Debian/etc.
	sftpServer := ""
	for _, cand := range []string{"/usr/lib/ssh/sftp-server", "/usr/libexec/openssh/sftp-server", "/usr/lib/openssh/sftp-server"} {
		if _, err := os.Stat(cand); err == nil {
			sftpServer = cand
			break
		}
	}
	if sftpServer == "" {
		t.Skip("sftp-server binary not found")
	}

	// Pick an unused loopback TCP port.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	// Generate isolated Ed25519 host key.
	hostPub, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostPEM, err := ssh.MarshalPrivateKey(hostPriv, "")
	if err != nil {
		t.Fatal(err)
	}
	hostKeyPath := filepath.Join(dir, "ssh_host_ed25519_key")
	if err := os.WriteFile(hostKeyPath, pem.EncodeToMemory(hostPEM), 0o600); err != nil {
		t.Fatal(err)
	}
	hostSSHPub, err := ssh.NewPublicKey(hostPub)
	if err != nil {
		t.Fatal(err)
	}

	// Write isolated authorized_keys (NEVER touches ~/.ssh/authorized_keys!).
	authKeysPath := filepath.Join(dir, "authorized_keys")
	bootLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(bootstrapPubKey))) + " bootstrap-test\n"
	if err := os.WriteFile(authKeysPath, []byte(bootLine), 0o600); err != nil {
		t.Fatal(err)
	}

	agentDir := filepath.Join(dir, "agent")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	pidPath := filepath.Join(dir, "sshd.pid")
	cfgPath := filepath.Join(dir, "sshd_config")
	baseCfg := fmt.Sprintf(`Port %d
ListenAddress 127.0.0.1
HostKey %s
PidFile %s
AuthorizedKeysFile %s
PubkeyAuthentication yes
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM no
StrictModes no
AllowAgentForwarding yes
Subsystem sftp %s
`, port, hostKeyPath, pidPath, authKeysPath, sftpServer)
	// OpenSSH 10.1+ puts forwarded agent sockets under ~/.ssh/agent unless
	// AgentSocketPath is set; older OpenSSH (e.g. Ubuntu 24.04 9.6p1) rejects it.
	cfgWithAgentPath := fmt.Sprintf("AgentSocketPath user:%s\n%s", agentDir, baseCfg)
	if err := os.WriteFile(cfgPath, []byte(cfgWithAgentPath), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(sshdBin, "-t", "-f", cfgPath).CombinedOutput(); err != nil &&
		strings.Contains(string(out), "Bad configuration option: AgentSocketPath") {
		if err := os.WriteFile(cfgPath, []byte(baseCfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cmd := exec.Command(sshdBin, "-D", "-e", "-f", cfgPath)
	var logBuf syncBuffer
	cmd.Stdout = &logBuf
	cmd.Stderr = &logBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start isolated sshd: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("sshd(%d) logs:\n%s", port, logBuf.String())
		}
	})

	// Wait for port to accept connections.
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 150*time.Millisecond)
		if err == nil {
			_ = c.Close()
			return &isolatedSSHD{port: port, authKeys: authKeysPath, hostPubKey: hostSSHPub, cmd: cmd}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("isolated sshd on port %d did not come up; logs:\n%s", port, logBuf.String())
	return nil
}

type isolatedAuthKeysS2SProvider struct {
	pool     *sshpool.Pool
	prober   *S2SProber
	authKeys map[string]string // siteID -> isolated authorized_keys path
}

func (p *isolatedAuthKeysS2SProvider) Probe(ctx context.Context, kind store.TaskKind, srcEndpoint, dstEndpoint string) S2SRouteDecision {
	srcSess, ok1 := p.pool.Get(strings.TrimPrefix(srcEndpoint, "sftp:"))
	dstSess, ok2 := p.pool.Get(strings.TrimPrefix(dstEndpoint, "sftp:"))
	if !ok1 || !ok2 {
		return S2SRouteDecision{RouteMode: store.RouteRelay, Reason: "session missing"}
	}
	return p.prober.ProbeWithAuthKeys(ctx, kind, srcSess, dstSess, p.authKeys[srcSess.Site.ID], p.authKeys[dstSess.Site.ID])
}

func (p *isolatedAuthKeysS2SProvider) Open(ctx context.Context, kind store.TaskKind, taskID string, mode store.RouteMode, srcEndpoint, dstEndpoint string) (S2STransport, error) {
	srcSess, ok1 := p.pool.Get(strings.TrimPrefix(srcEndpoint, "sftp:"))
	dstSess, ok2 := p.pool.Get(strings.TrimPrefix(dstEndpoint, "sftp:"))
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("session missing")
	}
	passiveID := dstSess.Site.ID
	if mode == store.RouteS2SPull {
		passiveID = srcSess.Site.ID
	}
	return OpenLiveS2SSessionWithAuthKeys(ctx, taskID, mode, p.pool, srcSess, dstSess, p.authKeys[passiveID])
}

// TestLiveDualOpenSSHS2SPushAndPull verifies REAL end-to-end S2S Push AND Pull across two isolated
// live OpenSSH sshd daemons (real virtual SSH Agent forwarding, real restricted authorized_keys forced
// command, real StrictHostKeyChecking=yes known_hosts, real rsync -a -s into exclusive staging path,
// real remote sha256sum verification, ZERO Relay fallback, and verified ephemeral key cleanup).
func TestLiveDualOpenSSHS2SPushAndPull(t *testing.T) {
	if _, err := exec.LookPath("sshd"); err != nil {
		t.Skip("sshd not installed")
	}
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed")
	}

	curUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	db, err := store.Open(filepath.Join(tmp, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Generate one bootstrap keypair for test client login to sshdA and sshdB.
	bootPub, bootPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	bootSSHPub, err := ssh.NewPublicKey(bootPub)
	if err != nil {
		t.Fatal(err)
	}
	bootPEM, err := ssh.MarshalPrivateKey(bootPriv, "")
	if err != nil {
		t.Fatal(err)
	}
	bootKeyPath := filepath.Join(tmp, "bootstrap_id_ed25519")
	if err := os.WriteFile(bootKeyPath, pem.EncodeToMemory(bootPEM), 0o600); err != nil {
		t.Fatal(err)
	}

	dirA := filepath.Join(tmp, "sshdA")
	dirB := filepath.Join(tmp, "sshdB")
	dataA := filepath.Join(tmp, "dataA")
	dataB := filepath.Join(tmp, "dataB")
	for _, d := range []string{dirA, dirB, dataA, dataB} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	sshdA := startIsolatedSSHD(t, dirA, bootSSHPub)
	sshdB := startIsolatedSSHD(t, dirB, bootSSHPub)

	// Pre-trust both isolated sshd host keys in a temp known_hosts file.
	khPath := filepath.Join(tmp, "known_hosts")
	khMgr := sshpool.NewKnownHostsManager(khPath)
	trustTestHostKey(t, khMgr, "127.0.0.1", sshdA.port, sshdA.hostPubKey)
	trustTestHostKey(t, khMgr, "127.0.0.1", sshdB.port, sshdB.hostPubKey)

	pool := sshpool.NewPool(nil, khMgr)
	defer pool.CloseAll()

	siteA := store.Site{
		ID:                   "siteA",
		Name:                 "Server-A",
		Host:                 "127.0.0.1",
		Port:                 sshdA.port,
		Username:             curUser.Username,
		AuthType:             store.AuthKey,
		KeyPath:              bootKeyPath,
		AllowS2SEphemeralKey: true,
	}
	siteB := store.Site{
		ID:                   "siteB",
		Name:                 "Server-B",
		Host:                 "127.0.0.1",
		Port:                 sshdB.port,
		Username:             curUser.Username,
		AuthType:             store.AuthKey,
		KeyPath:              bootKeyPath,
		AllowS2SEphemeralKey: true,
	}

	ctx := context.Background()
	sessA, err := pool.Connect(ctx, siteA, "")
	if err != nil {
		t.Fatalf("connect sshdA: %v", err)
	}
	sessB, err := pool.Connect(ctx, siteB, "")
	if err != nil {
		t.Fatalf("connect sshdB: %v", err)
	}
	if !sessA.ExecSupported || !sessA.RsyncAvailable || sessA.RemoteHashCmd == "" {
		t.Fatalf("sshdA capabilities missing: exec=%v rsync=%v hash=%q", sessA.ExecSupported, sessA.RsyncAvailable, sessA.RemoteHashCmd)
	}

	t.Run("RemoteHashPreservesFilename", func(t *testing.T) {
		path := filepath.Join(dataA, "hash with \\ and ' and\ntrailing newline\n")
		data := []byte("remote hash payload\n")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		digest, err := sessA.FS.RemoteFullHash(ctx, path)
		if err != nil || digest != ComputeBytesSHA256(data) {
			t.Fatalf("unexpected remote SHA-256 %q: %v", digest, err)
		}
	})

	t.Run("TemporaryKeyUsesPinnedHostKeyAtAlternateIP", func(t *testing.T) {
		peer := *sessB
		peer.Site.Host = "unresolvable-peer.invalid"
		transport, err := OpenLiveS2SSessionWithAuthKeys(ctx, "alternate-ip", store.RouteS2SPush, pool, sessA, &peer, sshdB.authKeys)
		if err != nil {
			t.Fatal(err)
		}
		defer transport.Close()
		transport.dialIP = netip.MustParseAddr("127.0.0.1")
		src := filepath.Join(dataA, "IP fallback file")
		stage := filepath.Join(dataB, "IP fallback stage")
		want := writeRandomFile(t, src, 128*1024)
		if err := os.WriteFile(stage, make([]byte, len(want)), 0o600); err != nil {
			t.Fatal(err)
		}
		stat, err := os.Stat(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(stage, stat.ModTime(), stat.ModTime()); err != nil {
			t.Fatal(err)
		}
		item := store.TransferItem{SrcPath: src, SourceSampleHash: rsyncSourceSnapshot}
		if err := transport.TransferFile(ctx, item, stage, ".tuu-partial.alternate-ip", nil); err != nil {
			t.Fatalf("temporary key rsync over the numeric address: %v", err)
		}
		got, err := os.ReadFile(stage)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("rsync stage contents do not match source: %v", err)
		}
	})

	resolver := func(ep string) (EndpointInfo, error) {
		session, ok := pool.Get(strings.TrimPrefix(ep, "sftp:"))
		if !ok {
			return EndpointInfo{}, fmt.Errorf("endpoint %s is disconnected", ep)
		}
		return EndpointInfo{FS: session.FS, Site: session.Site}, nil
	}

	t.Run("SameServerCopiesDirectoryWithoutRenamingSource", func(t *testing.T) {
		root := filepath.Join(dataA, "source folder")
		target := filepath.Join(dataA, "another folder")
		for _, dir := range []string{filepath.Join(root, "empty"), target} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		name := "payload's name\n"
		original := filepath.Join(root, name)
		want := writeRandomFile(t, original, 256*1024)
		q := NewQueue(db, resolver, nil)
		task, err := q.Enqueue(ctx, EnqueueRequest{
			Kind: store.TaskCopy, SrcEndpoint: "sftp:siteA", DstEndpoint: "sftp:siteA",
			SrcPath: root, DstDir: target, ServerToServer: ServerToServerPolicy{Disabled: true},
		})
		if err != nil {
			t.Fatal(err)
		}
		q.WaitTask(task.ID)
		result, err := db.GetTask(task.ID)
		if err != nil || result.State != store.StateDone || result.RouteMode != store.RouteSameHostCopy {
			t.Fatalf("same-server directory copy = %+v, %v", result, err)
		}
		for _, path := range []string{original, filepath.Join(result.DstPath, name)} {
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("file content mismatch at %q: %v", path, err)
			}
		}
		files, err := os.ReadDir(result.DstPath)
		if err != nil || len(files) != 2 || !files[0].IsDir() || files[0].Name() != "empty" {
			t.Fatalf("empty directory or staging cleanup failed: %v, %v", files, err)
		}
	})

	t.Run("SameServerCopyFallsBackAfterExecError", func(t *testing.T) {
		fs := vfs.NewSftpFS("copy-fallback", sessA.SFTP, nil)
		fs.SetRemoteCopyFunc(func(_ context.Context, _, stage string) error {
			if err := os.WriteFile(stage, []byte("incomplete"), 0o600); err != nil {
				return err
			}
			return errors.New("test remote copy did not finish")
		})
		source := filepath.Join(dataA, "fallback payload")
		want := writeRandomFile(t, source, 32*1024)
		target := filepath.Join(dataA, "fallback destination")
		q := NewQueue(db, func(string) (EndpointInfo, error) { return EndpointInfo{FS: fs}, nil }, nil)
		task, err := q.Enqueue(ctx, EnqueueRequest{Kind: store.TaskCopy, SrcEndpoint: fs.ID(), DstEndpoint: fs.ID(), SrcPath: source, DstDir: target})
		if err != nil {
			t.Fatal(err)
		}
		q.WaitTask(task.ID)
		result, err := db.GetTask(task.ID)
		if err != nil || result.State != store.StateDone || result.RouteMode != store.RouteSFTP {
			t.Fatalf("same-server fallback = %+v, %v", result, err)
		}
		if got, err := os.ReadFile(result.DstPath); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("fallback file contents mismatch: %v", err)
		}
		if files, err := os.ReadDir(target); err != nil || len(files) != 1 {
			t.Fatalf("fallback left staging files: %v, %v", files, err)
		}
	})

	provider := &isolatedAuthKeysS2SProvider{
		pool:   pool,
		prober: NewS2SProber(),
		authKeys: map[string]string{
			"siteA": sshdA.authKeys,
			"siteB": sshdB.authKeys,
		},
	}

	t.Run("RevokedPolicyRejectsCachedPushWithoutReconnecting", func(t *testing.T) {
		if _, err := db.UpsertSite(siteA); err != nil {
			t.Fatal(err)
		}
		if _, err := db.UpsertSite(siteB); err != nil {
			t.Fatal(err)
		}
		previous := provider.Probe(ctx, store.TaskCopy, "sftp:siteA", "sftp:siteB")
		if previous.RouteMode != store.RouteS2SPush {
			t.Fatalf("expected initially authorized push: %+v", previous)
		}
		currentPolicy := NewPoolS2SProvider(pool, db, nil)
		for _, site := range []store.Site{siteA, siteB} {
			site.AllowS2SEphemeralKey = false
			if _, err := db.UpsertSite(site); err != nil {
				t.Fatal(err)
			}
			currentPolicy.RevokeSite(site.ID)
		}
		if live, ok := pool.Get(siteB.ID); !ok || live != sessB || !live.Site.AllowS2SEphemeralKey {
			t.Fatal("test requires the original connected session with its old authorization snapshot")
		}
		if got := currentPolicy.Probe(ctx, store.TaskCopy, "sftp:siteA", "sftp:siteB"); got.RouteMode != store.RouteRelay {
			t.Fatalf("stale session authorization was reused: %+v", got)
		}
		if _, err := currentPolicy.Open(ctx, store.TaskCopy, "queued-before-revocation", previous.RouteMode, "sftp:siteA", "sftp:siteB"); !errors.Is(err, errS2SAuthorizationRevoked) {
			t.Fatalf("previously selected push was not rejected: %v", err)
		}
	})

	// 1. Live S2S PUSH (A -> B)
	t.Run("LiveS2SPush", func(t *testing.T) {
		srcFile := filepath.Join(dataA, "push payload.bin") // includes space to verify -s / POSIX quoting!
		wantBytes := writeRandomFile(t, srcFile, 256*1024)

		q := NewQueue(db, resolver, nil)
		q.SetS2SProvider(provider)

		task, err := q.Enqueue(ctx, EnqueueRequest{
			Kind:           store.TaskCopy,
			SrcEndpoint:    "sftp:siteA",
			DstEndpoint:    "sftp:siteB",
			SrcPath:        srcFile,
			DstDir:         dataB,
			ConflictPolicy: store.ConflictOverwrite,
		})
		if err != nil {
			t.Fatalf("enqueue push: %v", err)
		}
		q.WaitTask(task.ID)

		gotTask, _ := db.GetTask(task.ID)
		items, _ := db.ListItemsByTask(task.ID)
		itemErr := ""
		if len(items) > 0 {
			itemErr = items[0].ErrorMsg
		}
		if gotTask.State != store.StateDone {
			t.Fatalf("live push failed: state=%s err=%s itemErr=%s", gotTask.State, gotTask.ErrorMsg, itemErr)
		}
		if gotTask.RouteMode != store.RouteS2SPush {
			t.Fatalf("live push downgraded unexpectedly! route=%s taskErr=%q itemErr=%q", gotTask.RouteMode, gotTask.ErrorMsg, itemErr)
		}
		gotBytes, err := os.ReadFile(filepath.Join(dataB, "push payload.bin"))
		if err != nil || !bytes.Equal(gotBytes, wantBytes) {
			t.Fatalf("live push file mismatch: err=%v", err)
		}
		// Verify ephemeral key cleaned from B's authorized_keys.
		akB, _ := os.ReadFile(sshdB.authKeys)
		if strings.Contains(string(akB), "suox-ephemeral-") || strings.Contains(string(akB), "tuu-sftp-ephemeral-") {
			t.Fatalf("ephemeral key leaked in sshdB authorized_keys:\n%s", string(akB))
		}
	})

	// 2. Live S2S PULL (B <- A): disallow ephemeral key on B so router MUST choose Pull (key installed on A)!
	t.Run("LiveS2SPull", func(t *testing.T) {
		sessB.Site.AllowS2SEphemeralKey = false
		provider.prober.InvalidateAll()

		srcFile := filepath.Join(dataA, "pull's payload.bin") // includes apostrophe + space!
		wantBytes := writeRandomFile(t, srcFile, 256*1024)

		q := NewQueue(db, resolver, nil)
		q.SetS2SProvider(provider)

		task, err := q.Enqueue(ctx, EnqueueRequest{
			Kind:           store.TaskCopy,
			SrcEndpoint:    "sftp:siteA",
			DstEndpoint:    "sftp:siteB",
			SrcPath:        srcFile,
			DstDir:         dataB,
			ConflictPolicy: store.ConflictOverwrite,
		})
		if err != nil {
			t.Fatalf("enqueue pull: %v", err)
		}
		q.WaitTask(task.ID)

		gotTask, _ := db.GetTask(task.ID)
		items, _ := db.ListItemsByTask(task.ID)
		itemErr := ""
		if len(items) > 0 {
			itemErr = items[0].ErrorMsg
		}
		if gotTask.State != store.StateDone {
			t.Fatalf("live pull failed: state=%s err=%s itemErr=%s", gotTask.State, gotTask.ErrorMsg, itemErr)
		}
		if gotTask.RouteMode != store.RouteS2SPull {
			t.Fatalf("live pull downgraded unexpectedly! route=%s taskErr=%q itemErr=%q", gotTask.RouteMode, gotTask.ErrorMsg, itemErr)
		}
		gotBytes, err := os.ReadFile(filepath.Join(dataB, "pull's payload.bin"))
		if err != nil || !bytes.Equal(gotBytes, wantBytes) {
			t.Fatalf("live pull file mismatch: err=%v", err)
		}
		// Verify ephemeral key cleaned from A's authorized_keys.
		akA, _ := os.ReadFile(sshdA.authKeys)
		if strings.Contains(string(akA), "suox-ephemeral-") || strings.Contains(string(akA), "tuu-sftp-ephemeral-") {
			t.Fatalf("ephemeral key leaked in sshdA authorized_keys:\n%s", string(akA))
		}
	})

	t.Run("SameAccountInTwoProfiles", func(t *testing.T) {
		alias := siteA
		alias.ID = "siteAlias"
		alias.Host = "localhost"
		trustTestHostKey(t, khMgr, alias.Host, alias.Port, sshdA.hostPubKey)
		if _, err := pool.Connect(ctx, alias, ""); err != nil {
			t.Fatal(err)
		}
		defer pool.Disconnect(alias.ID)
		srcPath := filepath.Join(dataA, "same-account.bin")
		want := writeRandomFile(t, srcPath, 1024)
		q := NewQueue(db, resolver, nil)
		_, err := q.Enqueue(ctx, EnqueueRequest{
			Kind: store.TaskMove, SrcEndpoint: "sftp:siteA", DstEndpoint: "sftp:siteAlias",
			SrcPath: srcPath, DstDir: dataA, ConflictPolicy: store.ConflictResume,
		})
		if !errors.Is(err, ErrSameSourceAndTarget) {
			t.Fatalf("duplicate profile move must be rejected, got %v", err)
		}
		// Previously queued items also pass through the identity guard.
		task, item := createSingleItemTask(t, db, store.TaskMove, "sftp:siteA", "sftp:siteAlias", srcPath, srcPath, store.ConflictResume)
		if _, err := q.Engine().ExecuteItem(ctx, task, item); !errors.Is(err, ErrSameSourceAndTarget) {
			t.Fatalf("previously queued duplicate profile move must be rejected, got %v", err)
		}
		if got, err := os.ReadFile(srcPath); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("original was not preserved: %v", err)
		}
	})

	t.Run("ConservativeSameSiteMove", func(t *testing.T) {
		conservative := siteA
		conservative.ID = "siteConservative"
		conservative.ConservativeMove = true
		if _, err := pool.Connect(ctx, conservative, ""); err != nil {
			t.Fatal(err)
		}
		defer pool.Disconnect(conservative.ID)
		const endpoint = "sftp:siteConservative"
		q := NewQueue(db, resolver, nil)
		srcPath := filepath.Join(dataA, "keep.bin")
		want := writeRandomFile(t, srcPath, 1024)
		emptyDir := filepath.Join(dataA, "empty")
		if err := os.Mkdir(emptyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, source := range []string{srcPath, emptyDir} {
			task, err := q.Enqueue(ctx, EnqueueRequest{
				Kind: store.TaskMove, SrcEndpoint: endpoint, DstEndpoint: endpoint, SrcPath: source, DstDir: dataB,
			})
			if err != nil {
				t.Fatal(err)
			}
			q.WaitTask(task.ID)
			saved, err := db.GetTask(task.ID)
			if err != nil || saved.State != store.StateCompletedSourceRetain {
				t.Fatalf("expected conservative move to retain source: %+v, %v", saved, err)
			}
		}
		for _, path := range []string{srcPath, filepath.Join(dataB, "keep.bin")} {
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("wrong content at %s: %v", path, err)
			}
		}
		for _, path := range []string{emptyDir, filepath.Join(dataB, "empty")} {
			if st, err := os.Stat(path); err != nil || !st.IsDir() {
				t.Fatalf("expected directory at %s: %v", path, err)
			}
		}
	})

	t.Run("OfflineResumePreservesQuarantine", func(t *testing.T) {
		src := filepath.Join(dataA, "interrupted.bin")
		dst := filepath.Join(dataB, "interrupted.bin")
		want := writeRandomFile(t, src, 1024)
		if err := os.WriteFile(dst, want, 0o600); err != nil {
			t.Fatal(err)
		}
		task, item := createSingleItemTask(t, db, store.TaskMove, "sftp:siteA", "sftp:siteB", src, dst, store.ConflictResume)
		task.State = store.StateTransferring
		task.RouteMode = store.RouteS2SPush
		if err := db.UpdateTask(task); err != nil {
			t.Fatal(err)
		}
		item.State = store.StateQuarantiningSource
		item.QuarantinePath = src + ".tuu-del." + item.ID
		item.VerifyMode = store.VerifyFullSHA256
		item.ExpectedDigest = ComputeBytesSHA256(want)
		item.CommittedOffset = int64(len(want))
		if err := db.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
		if err := sessA.FS.RenameNoReplace(ctx, src, item.QuarantinePath); err != nil {
			t.Fatal(err)
		}
		pool.Disconnect(siteA.ID)
		q := NewQueue(db, resolver, nil)
		if err := q.ReconcileStaleTasksOnStartup(); err != nil {
			t.Fatal(err)
		}
		if err := q.ResumeTask(task.ID); err != nil {
			t.Fatal(err)
		}
		q.WaitTask(task.ID)
		if saved := reloadItem(t, db, task.ID); saved.State != item.State || saved.QuarantinePath != item.QuarantinePath || saved.CommittedOffset != item.CommittedOffset {
			t.Fatalf("offline resume lost recovery state: %+v", saved)
		}
		if saved, err := db.GetTask(task.ID); err != nil || saved.RouteMode != task.RouteMode {
			t.Fatalf("offline resume overwrote route: %+v, %v", saved, err)
		}
		if _, err := pool.Connect(ctx, siteA, ""); err != nil {
			t.Fatal(err)
		}
		if n := q.ResumeTasksForEndpoint("sftp:siteA"); n != 1 {
			t.Fatalf("expected one task resumed, got %d", n)
		}
		q.WaitTask(task.ID)
		if saved := reloadItem(t, db, task.ID); saved.State != store.StateDone {
			t.Fatalf("reconnected task did not finish: %+v", saved)
		}
		if _, err := os.Stat(item.QuarantinePath); !os.IsNotExist(err) {
			t.Fatalf("quarantine not cleared: %v", err)
		}
		if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("wrong destination content: %v", err)
		}
	})
}
