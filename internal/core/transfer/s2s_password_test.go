package transfer

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	sshpool "suox/internal/core/ssh"
	"suox/internal/core/store"
)

func TestPasswordS2SRouteRequiresAnAuthorizedSavedPair(t *testing.T) {
	key, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := ssh.NewPublicKey(key)
	if err != nil {
		t.Fatal(err)
	}
	src := &sshpool.ManagedSession{
		Site:          store.Site{ID: "initiator", Host: "compute.example", Port: 2222, Username: "operator", AuthType: store.AuthKey},
		ExecSupported: true, RsyncAvailable: true, RemoteHashCmd: "sha256sum", HostPublicKey: pin,
	}
	dst := &sshpool.ManagedSession{
		Site:          store.Site{ID: "peer", Host: "storage.example", Port: 9022, Username: "user@cluster", AuthType: store.AuthPassword},
		ExecSupported: true, RsyncAvailable: true, RemoteHashCmd: "sha256sum", HostPublicKey: pin,
	}
	if got := passwordRoute(store.TaskCopy, src, dst); got != store.RouteRelay {
		t.Fatalf("default route=%s, want relay", got)
	}
	dst.Site.S2SPasswordInitiatorID = src.Site.ID
	if got := passwordRoute(store.TaskCopy, src, dst); got != store.RouteS2SPush {
		t.Fatalf("upload route=%s, want push", got)
	}
	dst.Site.S2SPasswordInitiatorID = ""
	dst.Site.S2SPasswordInitiatorIDs = []string{src.Site.ID, "second"}
	if got := passwordRoute(store.TaskCopy, src, dst); got != store.RouteS2SPush {
		t.Fatalf("multi-authorized upload route=%s, want push", got)
	}
	if got := passwordRoute(store.TaskCopy, dst, src); got != store.RouteS2SPull {
		t.Fatalf("download route=%s, want pull from the same initiator", got)
	}
	other := *src
	other.Site.ID = "other"
	if got := passwordRoute(store.TaskCopy, &other, dst); got != store.RouteRelay {
		t.Fatalf("unapproved profile route=%s, want relay", got)
	}
	dst.Site.AuthType = store.AuthAgent
	if got := passwordRoute(store.TaskCopy, src, dst); got != store.RouteRelay {
		t.Fatalf("agent-authenticated peer route=%s, want relay", got)
	}
	dst.Site.AuthType = store.AuthPassword
	dst.RemoteHashCmd = ""
	if got := passwordRoute(store.TaskCopy, src, dst); got != store.RouteS2SPush {
		t.Fatalf("copy without a remote hash tool has route=%s, want push", got)
	}
	if got := passwordRoute(store.TaskMove, src, dst); got != store.RouteRelay {
		t.Fatalf("move without a remote hash tool has route=%s, want relay", got)
	}
	dst.HostPublicKey = nil
	if got := passwordRoute(store.TaskCopy, src, dst); got != store.RouteRelay {
		t.Fatalf("missing host pin route=%s, want relay", got)
	}
}

func TestS2SPeerIPKeepsDesktopProxyAddressesInASeparateAttempt(t *testing.T) {
	desktop := []netip.Addr{
		netip.MustParseAddr("192.0.2.146"),
		netip.MustParseAddr("::ffff:192.0.2.146"),
		netip.MustParseAddr("224.0.0.1"),
	}
	peer := []netip.Addr{
		netip.MustParseAddr("203.0.113.5"),
		netip.MustParseAddr("203.0.113.6"),
	}
	t.Run("tries peer DNS without probing the desktop proxy IP", func(t *testing.T) {
		var attempts [][]string
		got := selectS2SPeerIP(desktop, peer, func(candidates []string) map[string]bool {
			attempts = append(attempts, candidates)
			return map[string]bool{"203.0.113.6": true}
		})
		if got.String() != "203.0.113.6" || len(attempts) != 1 ||
			!slices.Equal(attempts[0], []string{"203.0.113.5", "203.0.113.6"}) {
			t.Fatalf("IP = %s, attempts = %v", got, attempts)
		}
	})
	t.Run("tries desktop DNS after unreachable peer addresses", func(t *testing.T) {
		var attempts [][]string
		got := selectS2SPeerIP(desktop, peer, func(candidates []string) map[string]bool {
			attempts = append(attempts, candidates)
			return map[string]bool{"192.0.2.146": true}
		})
		if got.String() != "192.0.2.146" || len(attempts) != 2 ||
			!slices.Equal(attempts[1], []string{"192.0.2.146"}) {
			t.Fatalf("IP = %s, attempts = %v", got, attempts)
		}
	})
}

func TestS2STCPProbeKeepsSuccessWhenAnotherAddressTimesOut(t *testing.T) {
	timeout, err := exec.LookPath("timeout")
	if err != nil {
		t.Skip("timeout is not installed")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	dir := t.TempDir()
	const slowProbe = `#!/bin/sh
if [ "$6" = 127.0.0.2 ]; then
    sleep 5
    exit 124
fi
exec "$TUU_TEST_REAL_TIMEOUT" "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "timeout"), []byte(slowProbe), 0o700); err != nil {
		t.Fatal(err)
	}
	port, key := startPasswordS2SFixture(t, func(string, []byte) bool { return true }, nil,
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "TUU_TEST_REAL_TIMEOUT="+timeout)
	kh := sshpool.NewKnownHostsManager(filepath.Join(dir, "known_hosts"))
	trustTestHostKey(t, kh, "127.0.0.1", port, key)
	pool := sshpool.NewPool(nil, kh)
	defer pool.CloseAll()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	sess, err := pool.Connect(ctx, store.Site{
		ID: "probe-host", Host: "127.0.0.1", Port: port, Username: "fixture", AuthType: store.AuthPassword,
	}, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	reachable := probeS2STCP(ctx, sess.Client, []string{"127.0.0.2", "127.0.0.1"}, port)
	if !reachable["127.0.0.1"] || reachable["127.0.0.2"] {
		t.Fatalf("probe lost the successful result when another candidate timed out: %v", reachable)
	}
}

func TestLivePasswordS2SRetriesByIPOnRemoteDNSFailure(t *testing.T) {
	for _, bin := range []string{"ssh", "mkfifo", "bash", "timeout"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s is not installed", bin)
		}
	}
	dir := t.TempDir()
	const fakeGetent = `#!/bin/sh
if [ "$1" = ahosts ] && [ "$2" = localhost ] && [ "$TUU_TEST_DNS_ROLE" = peer ]; then
    printf '127.0.0.1 STREAM localhost\n'
    exit 0
fi
exit 2
`
	if err := os.WriteFile(filepath.Join(dir, "getent"), []byte(fakeGetent), 0o700); err != nil {
		t.Fatal(err)
	}
	path := "PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")
	var dialedIP atomic.Bool
	var attempts atomic.Int32
	var sourceProbes, keyProbes atomic.Int32
	const testPassword = "DNS fallback fixture password"
	sourcePort, sourceKey := startPasswordS2SFixture(t, func(user string, secret []byte) bool {
		return user == "origin" && string(secret) == testPassword
	}, func(command string) bool {
		if command == "/bin/sh -s" {
			sourceProbes.Add(1)
		}
		if strings.HasSuffix(command, "'127.0.0.1' "+s2sPeerAlias) {
			dialedIP.Store(true)
		}
		return true
	}, path, "TUU_TEST_DNS_ROLE=initiator")
	peerPort, peerKey := startPasswordS2SFixture(t, func(user string, secret []byte) bool {
		attempts.Add(1)
		return user == "peer" && string(secret) == testPassword
	}, func(command string) bool {
		if strings.Contains(command, "PubkeyAuthentication") {
			keyProbes.Add(1)
			return false
		}
		return true
	}, path, "TUU_TEST_DNS_ROLE=peer")
	kh := sshpool.NewKnownHostsManager(filepath.Join(dir, "known_hosts"))
	trustTestHostKey(t, kh, "127.0.0.1", sourcePort, sourceKey)
	trustTestHostKey(t, kh, "localhost", peerPort, peerKey)
	pool := sshpool.NewPool(nil, kh)
	defer pool.CloseAll()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	connect := func(user, host string, port int) *sshpool.ManagedSession {
		t.Helper()
		session, err := pool.Connect(ctx, store.Site{
			ID: user, Host: host, Port: port, Username: user, AuthType: store.AuthPassword,
		}, testPassword)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	source := connect("origin", "127.0.0.1", sourcePort)
	connectedPeer := connect("peer", "localhost", peerPort)
	peer := *connectedPeer
	startAttempts := attempts.Load()
	transfer, err := openPasswordS2S(ctx, store.RouteS2SPush, source, &peer, testPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := transfer.Close(); err != nil {
		t.Fatal(err)
	}
	if !dialedIP.Load() || attempts.Load()-startAttempts != 1 {
		t.Fatalf("IP used = %v, password submissions = %d", dialedIP.Load(), attempts.Load()-startAttempts)
	}
	peer.HostPublicKey = sourceKey
	startAttempts = attempts.Load()
	if session, err := openPasswordS2S(ctx, store.RouteS2SPush, source, &peer, testPassword, "127.0.0.1"); !errors.Is(err, errPasswordHostKey) {
		if session != nil {
			_ = session.Close()
		}
		t.Fatalf("IP fallback with the wrong pinned host key: %v", err)
	}
	if attempts.Load() != startAttempts {
		t.Fatal("IP fallback submitted a password before verifying the original host key")
	}

	t.Run("subsequent task skips key and DNS probes", func(t *testing.T) {
		if !source.RsyncAvailable || !connectedPeer.RsyncAvailable || source.RemoteHashCmd == "" || connectedPeer.RemoteHashCmd == "" {
			t.Skip("rsync and a remote hash command are required")
		}
		db, err := store.Open(filepath.Join(dir, "route-cache.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.UpsertSite(source.Site); err != nil {
			t.Fatal(err)
		}
		site := connectedPeer.Site
		site.AllowS2SEphemeralKey = true
		site.S2SPasswordInitiatorID = source.Site.ID
		if _, err := db.UpsertSite(site); err != nil {
			t.Fatal(err)
		}
		provider := NewPoolS2SProvider(pool, db, func(string) (string, error) { return testPassword, nil })
		size := []byte("shared DNS fallback route fixture\n")
		srcFile := filepath.Join(dir, "route-source")
		if err := os.WriteFile(srcFile, size, 0o600); err != nil {
			t.Fatal(err)
		}
		predicted := provider.Probe(ctx, store.TaskCopy, "sftp:origin", "sftp:peer")
		if predicted.RouteMode != store.RouteS2SPush || keyProbes.Load() != 0 {
			t.Fatalf("enqueue performed remote key probe: route=%s probes=%d", predicted.RouteMode, keyProbes.Load())
		}
		first, err := provider.Open(ctx, store.TaskCopy, "first", predicted.RouteMode, "sftp:origin", "sftp:peer")
		if err != nil {
			t.Fatal(err)
		}
		defer first.Close()
		stage := filepath.Join(dir, "route-stage")
		if err := first.TransferFile(ctx, store.TransferItem{SrcPath: srcFile}, stage, ".partial", nil); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(stage); err != nil || !bytes.Equal(got, size) {
			t.Fatalf("first transfer staged the wrong data: %v", err)
		}
		_ = first.Close()
		provider.prober.InvalidateAll()
		if keyProbes.Load() == 0 {
			t.Fatal("initial transport did not check temporary key eligibility")
		}
		beforeSource, beforeKey, beforeAuth := sourceProbes.Load(), keyProbes.Load(), attempts.Load()
		second, err := provider.Open(ctx, store.TaskCopy, "second", predicted.RouteMode, "sftp:origin", "sftp:peer")
		if err != nil {
			t.Fatal(err)
		}
		defer second.Close()
		if sourceProbes.Load() != beforeSource || keyProbes.Load() != beforeKey || attempts.Load() != beforeAuth+1 {
			t.Fatalf("second setup added DNS/TCP probes=%d key probes=%d password submissions=%d",
				sourceProbes.Load()-beforeSource, keyProbes.Load()-beforeKey, attempts.Load()-beforeAuth)
		}
		_ = second.Close()
		authorizedPeer, ok := provider.authorizedSession("sftp:peer")
		if !ok || provider.recentPasswordRoute(source, authorizedPeer) != store.RouteS2SPush {
			t.Fatal("successful transfer did not retain its route")
		}
		provider.RevokePasswordSite(site.ID)
		if got := provider.recentPasswordRoute(source, authorizedPeer); got != store.RouteRelay {
			t.Fatalf("site revocation left a cached route: %s", got)
		}
	})
}

// Use real OpenSSH and rsync with an isolated password SSH fixture. The fixture
// provides SFTP and executes test commands on loopback without system accounts.
func TestLivePasswordS2SDirectoryAndRelay(t *testing.T) {
	for _, bin := range []string{"ssh", "rsync", "sha256sum", "mkfifo"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s is not installed", bin)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	const savedPassword = " test-fixTURE $$ '\\ \" "
	const initiatorUser = "operator"
	const peerUser = "writer@login-cluster"
	var attempts, rsyncCalls atomic.Int32
	var rejectRsync atomic.Bool
	var holdAuth atomic.Bool
	authPending := make(chan struct{}, 1)
	releaseAuth := make(chan struct{})
	defer close(releaseAuth)
	srcPort, srcKey := startPasswordS2SFixture(t, func(user string, password []byte) bool {
		return user == initiatorUser && string(password) == "origin-fixture"
	}, nil)
	dstPort, dstKey := startPasswordS2SFixture(t, func(user string, password []byte) bool {
		attempts.Add(1)
		if holdAuth.Load() {
			authPending <- struct{}{}
			<-releaseAuth
		}
		return user == peerUser && string(password) == savedPassword
	}, func(command string) bool {
		if strings.HasPrefix(command, "rsync --server") {
			return rsyncCalls.Add(1)%2 == 1 || !rejectRsync.Load()
		}
		return true
	})
	const host = "127.0.0.1"
	tmp := t.TempDir()
	kh := sshpool.NewKnownHostsManager(filepath.Join(tmp, "known_hosts"))
	trustTestHostKey(t, kh, host, srcPort, srcKey)
	trustTestHostKey(t, kh, host, dstPort, dstKey)
	pool := sshpool.NewPool(nil, kh)
	defer pool.CloseAll()
	src, err := pool.Connect(ctx, store.Site{
		ID: "src", Host: host, Port: srcPort, Username: initiatorUser, AuthType: store.AuthPassword,
	}, "origin-fixture")
	if err != nil {
		t.Fatal(err)
	}
	dst, err := pool.Connect(ctx, store.Site{
		ID: "dst", Host: host, Port: dstPort, Username: peerUser, AuthType: store.AuthPassword,
	}, savedPassword)
	if err != nil {
		t.Fatal(err)
	}
	inputDir := filepath.Join(tmp, "input")
	if err := os.Mkdir(inputDir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"alpha file":  bytes.Repeat([]byte("alpha\n"), 11000),
		"beta's file": bytes.Repeat([]byte("beta\n"), 14000),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(inputDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(filepath.Join(tmp, "password-transfer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.UpsertSite(src.Site); err != nil {
		t.Fatal(err)
	}
	peerSite := dst.Site
	resolver := func(ep string) (EndpointInfo, error) {
		session, ok := pool.Get(strings.TrimPrefix(ep, "sftp:"))
		if !ok {
			return EndpointInfo{}, fmt.Errorf("test endpoint %s not available", ep)
		}
		return EndpointInfo{FS: session.FS, Site: session.Site}, nil
	}
	tests := []struct {
		name       string
		password   string
		pin        ssh.PublicKey
		direction  store.RouteMode
		wantRoute  store.RouteMode
		attempts   int32
		rejectFile bool
		wantReason string
		disabled   bool
	}{
		{"disabled", savedPassword, dstKey, store.RouteS2SPush, store.RouteRelay, 0, false, "", true},
		{"push", savedPassword, dstKey, store.RouteS2SPush, store.RouteS2SPush, 1, false, "", false},
		{"pull-with-mutual-consent", savedPassword, dstKey, store.RouteS2SPull, store.RouteS2SPull, 1, false, "", false},
		{"wrong-password", "wrong-fixture", dstKey, store.RouteS2SPush, store.RouteRelay, 1, false, "authentication or SSH connection sharing failed", false},
		{"wrong-host-key", savedPassword, srcKey, store.RouteS2SPush, store.RouteRelay, 0, false, errPasswordHostKey.Error(), false},
		{"mid-directory-failure", savedPassword, dstKey, store.RouteS2SPush, store.RouteRelay, 1, true, "remote rsync over password SSH failed", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			startAttempts := attempts.Load()
			rsyncCalls.Store(0)
			rejectRsync.Store(tt.rejectFile)
			initiatorSite := src.Site
			if tt.name == "pull-with-mutual-consent" {
				initiatorSite.S2SPasswordInitiatorID = peerSite.ID
			}
			if _, err := db.UpsertSite(initiatorSite); err != nil {
				t.Fatal(err)
			}
			peerSite.S2SPasswordInitiatorID = src.Site.ID
			if tt.disabled {
				peerSite.S2SPasswordInitiatorID = ""
			}
			if _, err := db.UpsertSite(peerSite); err != nil {
				t.Fatal(err)
			}
			var provider S2SProvider = NewPoolS2SProvider(pool, db, func(id string) (string, error) {
				if id != peerSite.ID {
					return "", errors.New("unexpected credential requested")
				}
				return tt.password, nil
			})
			if tt.name == "wrong-host-key" {
				// Substitute only the transport's pin to simulate the gateway
				// presenting a different key on the remote-to-remote connection.
				peer := *dst
				peer.HostPublicKey = tt.pin
				provider = passwordFixtureProvider{
					mode: tt.direction,
					open: func(ctx context.Context) (S2STransport, error) {
						session, err := openPasswordS2S(ctx, tt.direction, src, &peer, tt.password, "")
						if err != nil {
							return nil, err
						}
						return session, nil
					},
				}
			}
			var fallback string
			q := NewQueue(db, resolver, func(ev ProgressEvent) {
				if strings.Contains(ev.Message, "fallback") {
					fallback = ev.Message
				}
			})
			q.SetS2SProvider(provider)
			out := filepath.Join(tmp, tt.name)
			if err := os.Mkdir(out, 0o700); err != nil {
				t.Fatal(err)
			}
			from, to := "sftp:src", "sftp:dst"
			if tt.direction == store.RouteS2SPull {
				from, to = to, from
			}
			task, err := q.Enqueue(ctx, EnqueueRequest{
				Kind: store.TaskCopy, SrcEndpoint: from, DstEndpoint: to,
				SrcPath: inputDir, DstDir: out, ConflictPolicy: store.ConflictOverwrite,
			})
			if err != nil {
				t.Fatal(err)
			}
			q.WaitTask(task.ID)
			result, err := db.GetTask(task.ID)
			if err != nil || result.State != store.StateDone || result.RouteMode != tt.wantRoute {
				t.Fatalf("task state=%s route=%s db error=%v reason=%q fallback=%q", result.State, result.RouteMode, err, result.ErrorMsg, fallback)
			}
			if got := attempts.Load() - startAttempts; got != tt.attempts {
				t.Fatalf("password submissions=%d, want %d", got, tt.attempts)
			}
			if !strings.Contains(fallback, tt.wantReason) || strings.Contains(fallback, savedPassword) {
				t.Fatalf("fallback did not report the expected sanitized error for %s", tt.name)
			}
			for name, want := range files {
				got, err := os.ReadFile(filepath.Join(out, "input", name))
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("destination file %q differs: %v", name, err)
				}
			}
			if tt.wantRoute != store.RouteRelay {
				items, err := db.ListItemsByTask(task.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, item := range items {
					if !item.IsDir && item.VerifyMode != store.VerifyRsync {
						t.Fatalf("item %q verification=%s", item.SrcPath, item.VerifyMode)
					}
				}
			}
		})
	}

	t.Run("cancel-during-authentication", func(t *testing.T) {
		holdAuth.Store(true)
		defer holdAuth.Store(false)
		setup, stop := context.WithCancel(ctx)
		defer stop()
		done := make(chan error, 1)
		go func() {
			session, err := openPasswordS2S(setup, store.RouteS2SPush, src, dst, savedPassword, "")
			if session != nil {
				_ = session.Close()
			}
			done <- err
		}()
		select {
		case <-authPending:
		case <-time.After(5 * time.Second):
			t.Fatal("OpenSSH did not reach password authentication")
		}
		var dir string
		if runtime.GOOS == "linux" {
			dir = inspectPasswordMasterProcess(t, dstPort, savedPassword)
		}
		stop()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled setup error=%v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("canceled setup did not stop promptly")
		}
		if dir != "" {
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("canceled authentication left its private directory: %v", err)
			}
		}
	})
}

func inspectPasswordMasterProcess(t *testing.T, port int, password string) string {
	t.Helper()
	paths, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		cmdline, err := os.ReadFile(path)
		if err != nil || !bytes.HasPrefix(cmdline, []byte("ssh\x00")) ||
			!bytes.Contains(cmdline, []byte("\x00-p\x00"+strconv.Itoa(port)+"\x00")) {
			continue
		}
		for _, arg := range bytes.Split(cmdline, []byte{0}) {
			dir := filepath.Dir(string(arg))
			if !passwordMasterDir.MatchString(dir) || filepath.Base(string(arg)) != "control" {
				continue
			}
			env, err := os.ReadFile(filepath.Join(filepath.Dir(path), "environ"))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(cmdline, []byte(password)) || bytes.Contains(env, []byte(password)) {
				t.Fatal("OpenSSH process arguments or environment contained the password")
			}
			info, err := os.Stat(dir)
			if err != nil || info.Mode().Perm() != 0o700 {
				t.Fatalf("SSH runtime directory was not private: %v", err)
			}
			return dir
		}
	}
	t.Fatal("could not inspect the authenticating OpenSSH process")
	return ""
}

type passwordFixtureProvider struct {
	mode store.RouteMode
	open func(context.Context) (S2STransport, error)
}

func (p passwordFixtureProvider) Probe(context.Context, store.TaskKind, string, string) S2SRouteDecision {
	return S2SRouteDecision{RouteMode: p.mode}
}

func (p passwordFixtureProvider) Open(ctx context.Context, _ store.TaskKind, _ string, _ store.RouteMode, _, _ string) (S2STransport, error) {
	return p.open(ctx)
}

func startPasswordS2SFixture(t *testing.T, authenticate func(string, []byte) bool, allowExec func(string) bool, env ...string) (int, ssh.PublicKey) {
	t.Helper()
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if !authenticate(c.User(), p) {
			return nil, errors.New("incorrect test credentials")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer raw.Close()
				conn, channels, requests, err := ssh.NewServerConn(raw, config)
				if err != nil {
					return
				}
				defer conn.Close()
				go ssh.DiscardRequests(requests)
				for entry := range channels {
					if entry.ChannelType() != "session" {
						_ = entry.Reject(ssh.UnknownChannelType, "only sessions supported")
						continue
					}
					ch, requests, err := entry.Accept()
					if err == nil {
						go servePasswordFixtureChannel(ch, requests, allowExec, env)
					}
				}
			}()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, signer.PublicKey()
}

func servePasswordFixtureChannel(ch ssh.Channel, requests <-chan *ssh.Request, allowExec func(string) bool, env []string) {
	defer ch.Close()
	for req := range requests {
		var args struct{ Value string }
		switch {
		case req.Type == "subsystem" && ssh.Unmarshal(req.Payload, &args) == nil && args.Value == "sftp":
			server, err := sftp.NewServer(ch)
			_ = req.Reply(err == nil, nil)
			if err == nil {
				_ = server.Serve()
				_ = server.Close()
			}
			return
		case req.Type == "exec" && ssh.Unmarshal(req.Payload, &args) == nil && (allowExec == nil || allowExec(args.Value)):
			in, feed, err := os.Pipe()
			if err != nil {
				_ = req.Reply(false, nil)
				return
			}
			defer in.Close()
			cmd := exec.Command("/bin/sh", "-c", args.Value)
			if len(env) > 0 {
				cmd.Env = append(cmd.Environ(), env...)
			}
			cmd.Stdin, cmd.Stdout, cmd.Stderr = in, ch, ch.Stderr()
			if err := cmd.Start(); err != nil {
				_ = feed.Close()
				_ = req.Reply(false, nil)
				return
			}
			_ = req.Reply(true, nil)
			go func() {
				defer feed.Close()
				_, _ = io.Copy(feed, ch)
			}()
			go ssh.DiscardRequests(requests)
			_ = cmd.Wait()
			status := max(cmd.ProcessState.ExitCode(), 0)
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{uint32(status)}))
			return
		default:
			_ = req.Reply(false, nil)
		}
	}
}
