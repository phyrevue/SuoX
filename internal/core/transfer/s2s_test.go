package transfer

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	sshpool "suox/internal/core/ssh"
	"suox/internal/core/store"
	"suox/internal/core/vfs"
)

func TestFormatKnownHostLine(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}

	line22 := sshpool.FormatKnownHostLine("10.0.0.5", 22, sshPub)
	if !strings.HasPrefix(line22, "10.0.0.5 ssh-ed25519 ") {
		t.Fatalf("unexpected port-22 known_hosts line: %s", line22)
	}
	lineCustom := sshpool.FormatKnownHostLine("10.0.0.5", 2222, sshPub)
	if !strings.HasPrefix(lineCustom, "[10.0.0.5]:2222 ssh-ed25519 ") {
		t.Fatalf("unexpected non-22 known_hosts line: %s", lineCustom)
	}
}

func TestParseRsyncProgress2Line(t *testing.T) {
	p1, ok := ParseRsyncProgress2Line("      1,234,567  45%   12.50MB/s    0:00:05")
	if !ok {
		t.Fatalf("expected classic rsync progress2 line to parse")
	}
	if p1.TransferredBytes != 1234567 || p1.Percent != 45 || p1.BytesPerSec != 12500000 || p1.ETA != "0:00:05" {
		t.Fatalf("unexpected parsed progress: %+v", p1)
	}

	p2, ok := ParseRsyncProgress2Line("            512K 100%  512.00kB/s    0:00:00 (xfr#1, to-chk=0/1)")
	if !ok {
		t.Fatalf("expected rsync 3.5+ suffixed line to parse")
	}
	if p2.TransferredBytes != 512000 || p2.Percent != 100 || p2.BytesPerSec != 512000 {
		t.Fatalf("unexpected parsed rsync 3.5 progress: %+v", p2)
	}
}

func TestBuildRsyncCommandNoAppendVerifyAndStagingPath(t *testing.T) {
	cmd := BuildRsyncCommand(RsyncCommandSpec{
		Mode:              store.RouteS2SPush,
		RemoteUser:        "deploy",
		RemoteHost:        "10.0.0.2",
		RemotePort:        2222,
		TmpKnownHostsPath: "/tmp/.tuu-kh-t1",
		PartialDirName:    ".tuu-partial.item1",
		SrcPath:           "/data/it's a file.bin",
		StageDstPath:      "/srv/.tuu-stage.item1/it's a file.bin",
	})
	if strings.Contains(cmd, "--append-verify") {
		t.Fatalf("rsync command must NOT contain --append-verify (conflicts with --partial-dir): %s", cmd)
	}
	if !strings.Contains(cmd, "rsync -a -L -s") {
		t.Fatalf("rsync must follow source symlinks so their target content is staged: %s", cmd)
	}
	if !strings.Contains(cmd, "--partial --partial-dir='.tuu-partial.item1'") {
		t.Fatalf("missing exclusive --partial-dir: %s", cmd)
	}
	if !strings.Contains(cmd, "StrictHostKeyChecking=yes") || !strings.Contains(cmd, "UserKnownHostsFile=/tmp/.tuu-kh-t1") {
		t.Fatalf("missing strict known_hosts options: %s", cmd)
	}
	if !strings.Contains(cmd, ".tuu-stage.item1") {
		t.Fatalf("rsync must write to exclusive staging path: %s", cmd)
	}
	if !strings.Contains(cmd, `it'\''s a file.bin`) {
		t.Fatalf("expected POSIX single-quote escaping for apostrophe: %s", cmd)
	}

	// HPC gateway usernames containing '@' must be passed via ssh -l instead of double-@ hostspec.
	hpcCmd := BuildRsyncCommand(RsyncCommandSpec{
		Mode:              store.RouteS2SPull,
		RemoteUser:        "researcher@cluster-a",
		RemoteHost:        "gateway.example.test",
		RemotePort:        22,
		TmpKnownHostsPath: "/tmp/.tuu-kh-hpc",
		PartialDirName:    ".tuu-partial.item2",
		SrcPath:           "/srv/source/data.npz",
		StageDstPath:      "/srv/destination/.tuu-stage.item2/data.npz",
	})
	if !strings.Contains(hpcCmd, "-l researcher@cluster-a") {
		t.Fatalf("expected -l flag for username containing @: %s", hpcCmd)
	}
	if strings.Contains(hpcCmd, "researcher@cluster-a@gateway.example.test") {
		t.Fatalf("must not emit double-@ rsync hostspec: %s", hpcCmd)
	}
	if !strings.Contains(hpcCmd, "'gateway.example.test:/srv/source/data.npz'") {
		t.Fatalf("expected clean host:path rsync spec: %s", hpcCmd)
	}
}

func TestEvaluateS2SRouteMatrix(t *testing.T) {
	readyA := S2SEndpointCaps{
		SiteID: "a", Host: "10.0.0.1", Port: 22,
		ExecSupported: true, RsyncAvailable: true, RemoteHashCmd: "sha256sum",
		AllowEphemeralKey: true, HasHostPublicKey: true, AuthKeysWritable: true,
	}
	readyB := S2SEndpointCaps{
		SiteID: "b", Host: "10.0.0.2", Port: 22,
		ExecSupported: true, RsyncAvailable: true, RemoteHashCmd: "sha256sum",
		AllowEphemeralKey: true, HasHostPublicKey: true, AuthKeysWritable: true,
	}

	t.Run("PushReady", func(t *testing.T) {
		dec := EvaluateS2SRoute(store.TaskCopy, readyA, readyB, func(from, host string, port int) bool { return true })
		if dec.RouteMode != store.RouteS2SPush {
			t.Fatalf("expected s2s_push, got %s (%s)", dec.RouteMode, dec.Reason)
		}
	})

	t.Run("OnlyPullAvailable_WhenPushUnauthorized", func(t *testing.T) {
		bNoAuth := readyB
		bNoAuth.AllowEphemeralKey = false
		dec := EvaluateS2SRoute(store.TaskCopy, readyA, bNoAuth, func(from, host string, port int) bool { return true })
		if dec.RouteMode != store.RouteS2SPull {
			t.Fatalf("expected fallback to s2s_pull when B disallows ephemeral key, got %s (%s)", dec.RouteMode, dec.Reason)
		}
	})

	t.Run("OnlyPullAvailable_WhenAtoBBlocked", func(t *testing.T) {
		dec := EvaluateS2SRoute(store.TaskCopy, readyA, readyB, func(from, host string, port int) bool {
			// A -> B blocked, B -> A open!
			return from == "b" && host == "10.0.0.1"
		})
		if dec.RouteMode != store.RouteS2SPull {
			t.Fatalf("expected s2s_pull when only B->A reachable, got %s (%s)", dec.RouteMode, dec.Reason)
		}
	})

	t.Run("MissingRemoteFullHash_ForcesRelay", func(t *testing.T) {
		bNoHash := readyB
		bNoHash.RemoteHashCmd = ""
		dec := EvaluateS2SRoute(store.TaskMove, readyA, bNoHash, func(from, host string, port int) bool { return true })
		if dec.RouteMode != store.RouteRelay {
			t.Fatalf("expected relay when remote full SHA-256 missing (to preserve zero-local-relay verify guarantee), got %s", dec.RouteMode)
		}
		if got := EvaluateS2SRoute(store.TaskCopy, readyA, bNoHash, func(string, string, int) bool { return true }); got.RouteMode != store.RouteS2SPush {
			t.Fatalf("copy does not require remote full SHA-256, got %s", got.RouteMode)
		}
	})

	t.Run("MissingRsync_ForcesRelay", func(t *testing.T) {
		aNoRsync := readyA
		aNoRsync.RsyncAvailable = false
		dec := EvaluateS2SRoute(store.TaskCopy, aNoRsync, readyB, func(from, host string, port int) bool { return true })
		if dec.RouteMode != store.RouteRelay {
			t.Fatalf("expected relay when rsync missing, got %s", dec.RouteMode)
		}
	})

	t.Run("SFTPOnly_ForcesRelay", func(t *testing.T) {
		bSftpOnly := readyB
		bSftpOnly.ExecSupported = false
		dec := EvaluateS2SRoute(store.TaskCopy, readyA, bSftpOnly, func(from, host string, port int) bool { return true })
		if dec.RouteMode != store.RouteRelay {
			t.Fatalf("expected relay for SFTP-only host, got %s", dec.RouteMode)
		}
	})
}

// Track every file-data API, including hashes that could fall back to reading the file locally.
type trackingMockFS struct {
	*mockFS
	localReadCalls  atomic.Int32
	openReadCalls   atomic.Int32
	remoteHashCalls atomic.Int32
	failRemoteHash  bool
}

func (f *trackingMockFS) OpenRead(ctx context.Context, p string, offset int64) (io.ReadCloser, error) {
	f.localReadCalls.Add(1)
	f.openReadCalls.Add(1)
	return f.mockFS.OpenRead(ctx, p, offset)
}

func (f *trackingMockFS) SampleHash(ctx context.Context, p string, size int64) (string, error) {
	f.localReadCalls.Add(1)
	return f.mockFS.SampleHash(ctx, p, size)
}

func (f *trackingMockFS) FullHash(ctx context.Context, p string) (string, error) {
	f.localReadCalls.Add(1)
	return f.mockFS.FullHash(ctx, p)
}

func (f *trackingMockFS) RemoteFullHash(ctx context.Context, p string) (string, error) {
	f.remoteHashCalls.Add(1)
	if f.failRemoteHash {
		return "", errors.New("remote hash command failed")
	}
	return f.LocalFS.FullHash(ctx, p)
}

type fakeS2STransport struct {
	taskID    string
	mode      store.RouteMode
	failOnRel string
	delay     time.Duration
	calls     atomic.Int32
	closed    atomic.Bool
}

func (f *fakeS2STransport) Mode() store.RouteMode { return f.mode }

func (f *fakeS2STransport) TransferFile(ctx context.Context, item store.TransferItem, stageDstPath, partialDirName string, onProgress func(RsyncProgress)) error {
	f.calls.Add(1)
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if f.failOnRel != "" && item.RelPath == f.failOnRel {
		// Simulate partial write inside stage before failing S2S connection.
		_ = os.WriteFile(stageDstPath, []byte("HALF_S2S_STAGE"), 0o644)
		return errors.New("simulated A->B network drop mid-directory")
	}
	data, err := os.ReadFile(item.SrcPath)
	if err != nil {
		return err
	}
	if err := os.WriteFile(stageDstPath, data, 0o644); err != nil {
		return err
	}
	if onProgress != nil {
		onProgress(RsyncProgress{TransferredBytes: int64(len(data)), Percent: 100, BytesPerSec: 100 * 1000 * 1000})
	}
	return nil
}

func (f *fakeS2STransport) Close() error {
	f.closed.Store(true)
	return nil
}

type routeAttempt struct {
	fakeS2STransport
	err error
}

func (r *routeAttempt) TransferFile(context.Context, store.TransferItem, string, string, func(RsyncProgress)) error {
	return r.err
}

func TestS2SRoutePlanRetriesOnlyInitialKeyAuthentication(t *testing.T) {
	ctx := context.Background()
	push := &routeAttempt{fakeS2STransport: fakeS2STransport{mode: store.RouteS2SPush}, err: errS2SKeyAuthentication}
	pull := &routeAttempt{fakeS2STransport: fakeS2STransport{mode: store.RouteS2SPull}, err: errS2SKeyAuthentication}
	password := &routeAttempt{fakeS2STransport: fakeS2STransport{mode: store.RouteS2SPush}}
	plan := &s2sRoutePlan{
		S2STransport: push,
		remaining: []func(context.Context) (S2STransport, error){
			func(context.Context) (S2STransport, error) { return pull, nil },
			func(context.Context) (S2STransport, error) { return password, nil },
		},
	}
	defer plan.Close()
	if err := plan.TransferFile(ctx, store.TransferItem{}, "", "", nil); err != nil || plan.S2STransport != password {
		t.Fatalf("expected to fall back to password after both key routes: %v", err)
	}
	if !push.closed.Load() || !pull.closed.Load() {
		t.Fatal("failed key route remained open")
	}
	password.err = errors.New("rsync failed")
	if err := plan.TransferFile(ctx, store.TransferItem{}, "", "", nil); !errors.Is(err, password.err) {
		t.Fatalf("expected file failure to propagate to relay: %v", err)
	}
}

func TestS2SRevocationCancelsTransferWithoutCancelingQueueTask(t *testing.T) {
	provider := &PoolS2SProvider{active: make(map[*authorizedS2STransport]string)}
	scope, cancel := context.WithCancelCause(context.Background())
	defer cancel(context.Canceled)
	live := &fakeS2STransport{delay: time.Minute}
	transport := &authorizedS2STransport{
		S2STransport: live, ctx: scope, cancel: cancel, provider: provider,
	}
	provider.active[transport] = "receiving-site"
	done := make(chan error, 1)
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	go func() { done <- transport.TransferFile(ctx, store.TransferItem{}, "", "", nil) }()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for live.calls.Load() == 0 {
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("direct transfer did not start")
		}
	}
	provider.RevokeSite("unrelated-site")
	if context.Cause(scope) != nil {
		t.Fatal("unrelated site's revocation canceled the transfer")
	}
	provider.RevokeSite("receiving-site")
	select {
	case err := <-done:
		if !errors.Is(err, errS2SAuthorizationRevoked) || ctx.Err() != nil {
			t.Fatalf("expected direct transfer to stop while the queue remains eligible for relay: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("direct transfer did not stop on revocation")
	}
}

type fakeS2SProvider struct {
	decision   S2SRouteDecision
	failOnRel  string
	delay      time.Duration
	mu         sync.Mutex
	openedList []*fakeS2STransport
	probes     atomic.Int32
}

func (p *fakeS2SProvider) Probe(ctx context.Context, kind store.TaskKind, srcEndpoint, dstEndpoint string) S2SRouteDecision {
	p.probes.Add(1)
	return p.decision
}

func TestServerToServerPolicyAppliesPerFile(t *testing.T) {
	for _, tc := range []struct {
		name      string
		policy    ServerToServerPolicy
		wantLarge bool
	}{
		{"disabled", ServerToServerPolicy{Disabled: true}, false},
		{"none exceed the threshold", ServerToServerPolicy{MinBytes: 256}, false},
		{"mixed directory", ServerToServerPolicy{MinBytes: 128}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, src, dst := newTestEnv(t)
			for i, size := range []int{128, 256, 64, 256} {
				writeRandomFile(t, filepath.Join(src, fmt.Sprintf("%d.bin", i)), size)
			}
			a := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:a", kind: vfs.EndpointSFTP}
			b := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:b", kind: vfs.EndpointSFTP}
			q := NewQueue(db, func(id string) (EndpointInfo, error) {
				if id == a.ID() {
					return EndpointInfo{FS: a}, nil
				}
				return EndpointInfo{FS: b}, nil
			}, nil)
			provider := &fakeS2SProvider{decision: S2SRouteDecision{RouteMode: store.RouteS2SPush}}
			q.SetS2SProvider(provider)
			task, err := q.Enqueue(t.Context(), EnqueueRequest{
				Kind: store.TaskCopy, SrcEndpoint: a.ID(), DstEndpoint: b.ID(), SrcPath: src, DstDir: dst,
				ServerToServer: tc.policy,
			})
			if err != nil {
				t.Fatal(err)
			}
			q.WaitTask(task.ID)
			finished, err := db.GetTask(task.ID)
			if err != nil || finished.State != store.StateDone || isServerToServer(finished.RouteMode) != tc.wantLarge {
				t.Fatalf("unexpected task result: %+v, %v", finished, err)
			}
			items, err := db.ListItemsByTask(task.ID)
			if err != nil || len(items) != 5 {
				t.Fatalf("unexpected task items: %+v, %v", items, err)
			}
			for _, item := range items {
				expected := tc.wantLarge && !item.IsDir && item.SourceSize > tc.policy.MinBytes
				if isServerToServer(item.RouteMode) != expected {
					t.Fatalf("wrong route for size %d: %s", item.SourceSize, item.RouteMode)
				}
			}
			if tc.wantLarge {
				if provider.probes.Load() != 1 || len(provider.openedList) != 1 || provider.openedList[0].calls.Load() != 2 {
					t.Fatal("eligible files did not reuse one direct session")
				}
			} else if provider.probes.Load() != 0 || len(provider.openedList) != 0 {
				t.Fatal("ineligible files triggered direct SSH setup")
			}
		})
	}
}

func (p *fakeS2SProvider) Open(ctx context.Context, kind store.TaskKind, taskID string, mode store.RouteMode, srcEndpoint, dstEndpoint string) (S2STransport, error) {
	tr := &fakeS2STransport{
		taskID:    taskID,
		mode:      mode,
		failOnRel: p.failOnRel,
		delay:     p.delay,
	}
	p.mu.Lock()
	p.openedList = append(p.openedList, tr)
	p.mu.Unlock()
	return tr, nil
}

func TestS2SDirectStagingZeroLocalTrafficAndUnifiedCommit(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	srcPath := filepath.Join(srcDir, "payload.bin")
	origData := writeRandomFile(t, srcPath, 256*1024)

	fsA := &trackingMockFS{mockFS: &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:a", kind: vfs.EndpointSFTP, remoteFullHash: true}}
	fsB := &trackingMockFS{mockFS: &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:b", kind: vfs.EndpointSFTP, remoteFullHash: true}}
	resolver := func(id string) (EndpointInfo, error) {
		if id == "sftp:a" {
			return EndpointInfo{FS: fsA}, nil
		}
		return EndpointInfo{FS: fsB}, nil
	}

	prov := &fakeS2SProvider{decision: S2SRouteDecision{RouteMode: store.RouteS2SPush}}
	q := NewQueue(db, resolver, nil)
	q.SetS2SProvider(prov)

	task, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:           store.TaskMove,
		SrcEndpoint:    "sftp:a",
		DstEndpoint:    "sftp:b",
		SrcPath:        srcPath,
		DstDir:         dstDir,
		ConflictPolicy: store.ConflictOverwrite,
	})
	if err != nil {
		t.Fatalf("enqueue s2s move: %v", err)
	}
	q.WaitTask(task.ID)

	gotTask, _ := db.GetTask(task.ID)
	if gotTask.State != store.StateDone || gotTask.RouteMode != store.RouteS2SPush {
		t.Fatalf("expected done via s2s_push, got state=%s route=%s err=%s", gotTask.State, gotTask.RouteMode, gotTask.ErrorMsg)
	}
	if fsA.localReadCalls.Load() != 0 || fsB.localReadCalls.Load() != 0 {
		t.Fatalf("S2S transfer or verification used a local file-data API: A=%d B=%d", fsA.localReadCalls.Load(), fsB.localReadCalls.Load())
	}
	if fsA.remoteHashCalls.Load() < 3 || fsB.remoteHashCalls.Load() != 2 {
		t.Fatalf("source, stage, published target, and quarantined source must be verified remotely without redundant stage re-hash (got A=%d B=%d)", fsA.remoteHashCalls.Load(), fsB.remoteHashCalls.Load())
	}
	if item := reloadItem(t, db, task.ID); item.VerifyMode != store.VerifyRemoteSHA256 {
		t.Fatalf("commit recovery lost remote-only verification: %s", item.VerifyMode)
	}
	gotDst, err := os.ReadFile(filepath.Join(dstDir, "payload.bin"))
	if err != nil || !bytes.Equal(gotDst, origData) {
		t.Fatalf("destination mismatch after S2S commit")
	}
	if _, err := os.Stat(srcPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected source deleted after verified S2S move")
	}
	if len(prov.openedList) != 1 || !prov.openedList[0].closed.Load() {
		t.Fatalf("expected S2S session opened once and cleanly closed")
	}
}

type rsyncFileIdentityFixture struct {
	*trackingMockFS
	stage os.FileInfo
}

func (f *rsyncFileIdentityFixture) FileID(_ context.Context, path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if f.stage == nil {
		f.stage = info
	}
	if os.SameFile(f.stage, info) {
		return "verified-stage", nil
	}
	return "different-file", nil
}

func TestS2SCopyUsesRsyncChecksumAndRecoversCommitWithoutHashing(t *testing.T) {
	for _, tt := range []struct {
		name         string
		oldSnapshot  bool
		replaceAfter bool
	}{
		{name: "existing verified stage identity"},
		{name: "replacement with identical size and timestamp", oldSnapshot: true, replaceAfter: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, srcDir, dstDir := newTestEnv(t)
			srcPath, dstPath := filepath.Join(srcDir, "file"), filepath.Join(dstDir, "file")
			content := writeRandomFile(t, srcPath, 256*1024)
			src := &trackingMockFS{mockFS: &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:a", kind: vfs.EndpointSFTP}, failRemoteHash: true}
			dst := &rsyncFileIdentityFixture{trackingMockFS: &trackingMockFS{
				mockFS: &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:b", kind: vfs.EndpointSFTP}, failRemoteHash: true,
			}}
			task, item := createSingleItemTask(t, db, store.TaskCopy, "sftp:a", "sftp:b", srcPath, dstPath, store.ConflictOverwrite)
			item.RouteMode = store.RouteS2SPush
			if tt.oldSnapshot {
				info, err := os.Stat(srcPath)
				if err != nil {
					t.Fatal(err)
				}
				item.SourceSize, item.SourceMtime = info.Size(), info.ModTime().Unix()
				item.SourceSampleHash = fullSnapshotPrefix + ComputeBytesSHA256(content)
			}
			engine := NewEngine(db, func(id string) (EndpointInfo, error) {
				if id == "sftp:a" {
					return EndpointInfo{FS: src}, nil
				}
				return EndpointInfo{FS: dst}, nil
			}, nil)
			engine.Faults = &FaultHooks{OnAfterTargetRenameBeforeCommit: func(store.TransferItem) error { return ErrInjectedCrash }}
			transport := &fakeS2STransport{mode: store.RouteS2SPush}
			ctx := context.Background()
			if _, err := engine.ExecuteItemWithS2S(ctx, task, item, transport); !errors.Is(err, ErrInjectedCrash) {
				t.Fatalf("copy should reach publication using rsync verification: %v", err)
			}
			saved := reloadItem(t, db, task.ID)
			if saved.VerifyMode != store.VerifyRsync || saved.State != store.StateCommitting || transport.calls.Load() != 1 {
				t.Fatalf("verify mode=%s, state=%s, rsync calls=%d", saved.VerifyMode, saved.State, transport.calls.Load())
			}
			if tt.replaceAfter {
				old, err := os.Stat(dstPath)
				if err != nil {
					t.Fatal(err)
				}
				replacement := filepath.Join(dstDir, "replacement")
				if err := os.WriteFile(replacement, make([]byte, len(content)), old.Mode().Perm()); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(replacement, old.ModTime(), old.ModTime()); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(replacement, dstPath); err != nil {
					t.Fatal(err)
				}
			}
			engine.Faults = nil
			result, err := engine.ExecuteItem(ctx, task, saved)
			if tt.replaceAfter {
				if !errors.Is(err, ErrVerifyMismatch) || result.State != store.StateCommitting {
					t.Fatalf("replacement must not be accepted as the verified file: state=%s, err=%v", result.State, err)
				}
			} else if err != nil || result.State != store.StateDone {
				t.Fatalf("could not recover verified rsync copy: state=%s, err=%v", result.State, err)
			}
			if src.localReadCalls.Load()+dst.localReadCalls.Load()+src.remoteHashCalls.Load()+dst.remoteHashCalls.Load() != 0 {
				t.Fatal("ordinary direct copy performed an application file read or hash")
			}
			if data, err := os.ReadFile(srcPath); err != nil || !bytes.Equal(data, content) {
				t.Fatalf("copy did not preserve the source: %v", err)
			}
		})
	}
}

func TestS2SRemoteHashFailureDoesNotDownloadOrPublish(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	srcPath := filepath.Join(srcDir, "payload.bin")
	dstPath := filepath.Join(dstDir, "payload.bin")
	writeRandomFile(t, srcPath, 4096)
	src := &trackingMockFS{mockFS: &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:a", kind: vfs.EndpointSFTP}}
	dst := &trackingMockFS{mockFS: &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:b", kind: vfs.EndpointSFTP}, failRemoteHash: true}
	task, item := createSingleItemTask(t, db, store.TaskMove, "sftp:a", "sftp:b", srcPath, dstPath, store.ConflictOverwrite)
	item.RouteMode = store.RouteS2SPush
	engine := NewEngine(db, func(id string) (EndpointInfo, error) {
		if id == "sftp:a" {
			return EndpointInfo{FS: src}, nil
		}
		return EndpointInfo{FS: dst}, nil
	}, nil)
	if _, err := engine.ExecuteItemWithS2S(context.Background(), task, item, &fakeS2STransport{mode: store.RouteS2SPush}); err == nil {
		t.Fatal("expected remote hash error")
	}
	if src.localReadCalls.Load() != 0 || dst.localReadCalls.Load() != 0 {
		t.Fatal("remote hash failure triggered local readback")
	}
	if _, err := os.Stat(srcPath); err != nil {
		t.Fatalf("source not preserved: %v", err)
	}
	if _, err := os.Stat(dstPath); !os.IsNotExist(err) {
		t.Fatalf("unverified destination was published: %v", err)
	}
}

func TestS2SDirectoryMidwayFallbackToRelaySkipsCompletedFiles(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	dirPath := filepath.Join(srcDir, "bundle")
	if err := os.MkdirAll(dirPath, 0o755); err != nil {
		t.Fatal(err)
	}
	d1 := writeRandomFile(t, filepath.Join(dirPath, "1_first.bin"), 64*1024)
	d2 := writeRandomFile(t, filepath.Join(dirPath, "2_second.bin"), 64*1024)
	d3 := writeRandomFile(t, filepath.Join(dirPath, "3_third.bin"), 64*1024)

	fsA := &trackingMockFS{mockFS: &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:a", kind: vfs.EndpointSFTP, remoteFullHash: true}}
	fsB := &trackingMockFS{mockFS: &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:b", kind: vfs.EndpointSFTP, remoteFullHash: true}}
	resolver := func(id string) (EndpointInfo, error) {
		if id == "sftp:a" {
			return EndpointInfo{FS: fsA}, nil
		}
		return EndpointInfo{FS: fsB}, nil
	}

	// File 1 & 2 succeed via S2S; File 3 triggers mid-directory S2S network failure -> fallback to Relay ONLY for File 3!
	prov := &fakeS2SProvider{
		decision:  S2SRouteDecision{RouteMode: store.RouteS2SPull},
		failOnRel: "3_third.bin",
	}
	q := NewQueue(db, resolver, nil)
	q.SetS2SProvider(prov)

	task, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:           store.TaskCopy,
		SrcEndpoint:    "sftp:a",
		DstEndpoint:    "sftp:b",
		SrcPath:        dirPath,
		DstDir:         dstDir,
		ConflictPolicy: store.ConflictOverwrite,
	})
	if err != nil {
		t.Fatalf("enqueue dir s2s: %v", err)
	}
	q.WaitTask(task.ID)

	gotTask, _ := db.GetTask(task.ID)
	if gotTask.State != store.StateDone {
		t.Fatalf("expected directory task done after fallback, got %s (%s)", gotTask.State, gotTask.ErrorMsg)
	}
	// Only 1_first & 2_second ran via S2S, and ONLY 3_third read locally via Relay (exactly 1 OpenRead on fsA)!
	if fsA.openReadCalls.Load() != 1 {
		t.Fatalf("expected ONLY the failed file (3_third.bin) to fall back to local Relay read, got OpenRead calls=%d", fsA.openReadCalls.Load())
	}
	for name, want := range map[string][]byte{"1_first.bin": d1, "2_second.bin": d2, "3_third.bin": d3} {
		got, err := os.ReadFile(filepath.Join(dstDir, "bundle", name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("file %s content mismatch", name)
		}
	}
}

func TestConcurrentSameSiteS2STasksIsolatedSessions(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	f1 := filepath.Join(srcDir, "c1.bin")
	f2 := filepath.Join(srcDir, "c2.bin")
	d1 := writeRandomFile(t, f1, 128*1024)
	d2 := writeRandomFile(t, f2, 128*1024)

	fsA := &trackingMockFS{mockFS: &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:a", kind: vfs.EndpointSFTP, remoteFullHash: true}}
	fsB := &trackingMockFS{mockFS: &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:b", kind: vfs.EndpointSFTP, remoteFullHash: true}}
	resolver := func(id string) (EndpointInfo, error) {
		if id == "sftp:a" {
			return EndpointInfo{FS: fsA}, nil
		}
		return EndpointInfo{FS: fsB}, nil
	}

	prov := &fakeS2SProvider{
		decision: S2SRouteDecision{RouteMode: store.RouteS2SPush},
		delay:    80 * time.Millisecond,
	}
	q := NewQueue(db, resolver, nil)
	q.SetS2SProvider(prov)

	t1, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind: store.TaskCopy, SrcEndpoint: "sftp:a", DstEndpoint: "sftp:b",
		SrcPath: f1, DstDir: dstDir, ConflictPolicy: store.ConflictOverwrite,
	})
	if err != nil {
		t.Fatal(err)
	}
	t2, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind: store.TaskCopy, SrcEndpoint: "sftp:a", DstEndpoint: "sftp:b",
		SrcPath: f2, DstDir: dstDir, ConflictPolicy: store.ConflictOverwrite,
	})
	if err != nil {
		t.Fatal(err)
	}

	q.WaitTask(t1.ID)
	q.WaitTask(t2.ID)

	if len(prov.openedList) != 2 {
		t.Fatalf("expected 2 isolated S2S sessions for 2 concurrent same-site tasks, got %d", len(prov.openedList))
	}
	if prov.openedList[0].taskID == prov.openedList[1].taskID {
		t.Fatalf("concurrent tasks must not share the same S2S session")
	}
	if !prov.openedList[0].closed.Load() || !prov.openedList[1].closed.Load() {
		t.Fatalf("both isolated S2S sessions must be closed cleanly")
	}

	got1, _ := os.ReadFile(filepath.Join(dstDir, "c1.bin"))
	got2, _ := os.ReadFile(filepath.Join(dstDir, "c2.bin"))
	if !bytes.Equal(got1, d1) || !bytes.Equal(got2, d2) {
		t.Fatalf("concurrent S2S outputs corrupted")
	}
}

func TestWriteRemoteTempFileCommandRefusesSymlinkPlant(t *testing.T) {
	tmp := t.TempDir()
	victim := filepath.Join(tmp, "victim")
	if err := os.WriteFile(victim, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	plant := filepath.Join(tmp, "known_hosts")
	if err := os.Symlink(victim, plant); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", writeRemoteTempFileCommand(plant))
	cmd.Stdin = strings.NewReader("attacker line\n")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("noclobber write succeeded over symlink plant: %s", out)
	}
	got, err := os.ReadFile(victim)
	if err != nil || string(got) != "original" {
		t.Fatalf("victim modified through symlink: %q (err %v)", got, err)
	}
	info, err := os.Stat(victim)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("victim permissions changed through symlink: %o (err %v)", info.Mode().Perm(), err)
	}
}

func TestWriteRemoteTempFileCommandCreatesOwnerOnlyFile(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "known_hosts")
	cmd := exec.Command("/bin/sh", "-c", writeRemoteTempFileCommand(path))
	cmd.Stdin = strings.NewReader("host key line\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("write failed: %v: %s", err, out)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 0600", info.Mode().Perm())
	}
}

type gatedS2SProvider struct {
	mu      sync.Mutex
	active  map[string]int
	peak    map[string]int
	started chan string
	release chan struct{}
	delay   time.Duration
}

func (p *gatedS2SProvider) Probe(ctx context.Context, kind store.TaskKind, srcEndpoint, dstEndpoint string) S2SRouteDecision {
	return S2SRouteDecision{RouteMode: store.RouteS2SPush}
}

func (p *gatedS2SProvider) Open(ctx context.Context, kind store.TaskKind, taskID string, mode store.RouteMode, srcEndpoint, dstEndpoint string) (S2STransport, error) {
	key := srcEndpoint + "->" + dstEndpoint
	p.mu.Lock()
	if p.active == nil {
		p.active = make(map[string]int)
		p.peak = make(map[string]int)
	}
	p.active[key]++
	if p.active[key] > p.peak[key] {
		p.peak[key] = p.active[key]
	}
	p.mu.Unlock()
	if p.started != nil {
		p.started <- taskID
	}
	return &gatedS2STransport{
		provider: p,
		key:      key,
		mode:     mode,
		release:  p.release,
		delay:    p.delay,
	}, nil
}

type gatedS2STransport struct {
	provider *gatedS2SProvider
	key      string
	mode     store.RouteMode
	release  chan struct{}
	delay    time.Duration
	once     sync.Once
}

func (t *gatedS2STransport) Mode() store.RouteMode { return t.mode }

func (t *gatedS2STransport) TransferFile(ctx context.Context, item store.TransferItem, stageDstPath, partialDirName string, onProgress func(RsyncProgress)) error {
	if t.release != nil {
		select {
		case <-t.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if t.delay > 0 {
		select {
		case <-time.After(t.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	data, err := os.ReadFile(item.SrcPath)
	if err != nil {
		return err
	}
	return os.WriteFile(stageDstPath, data, 0o644)
}

func (t *gatedS2STransport) Close() error {
	t.once.Do(func() {
		t.provider.mu.Lock()
		t.provider.active[t.key]--
		t.provider.mu.Unlock()
	})
	return nil
}

func TestS2SConcurrencyLimitQueuesExcessTasksWithoutFallback(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	fsA := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:a", kind: vfs.EndpointSFTP, remoteFullHash: true}
	fsB := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:b", kind: vfs.EndpointSFTP, remoteFullHash: true}
	fsC := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:c", kind: vfs.EndpointSFTP, remoteFullHash: true}
	fsD := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:d", kind: vfs.EndpointSFTP, remoteFullHash: true}

	q := NewQueue(db, func(id string) (EndpointInfo, error) {
		switch id {
		case fsA.ID():
			return EndpointInfo{FS: fsA}, nil
		case fsB.ID():
			return EndpointInfo{FS: fsB}, nil
		case fsC.ID():
			return EndpointInfo{FS: fsC}, nil
		default:
			return EndpointInfo{FS: fsD}, nil
		}
	}, nil)
	prov := &gatedS2SProvider{delay: 60 * time.Millisecond}
	q.SetS2SProvider(prov)

	var tasks []store.TransferTask
	for i := 0; i < 6; i++ {
		p := filepath.Join(srcDir, fmt.Sprintf("f%d.npz", i))
		writeRandomFile(t, p, 32*1024)
		task, err := q.Enqueue(t.Context(), EnqueueRequest{
			Kind:           store.TaskCopy,
			SrcEndpoint:    fsA.ID(),
			DstEndpoint:    fsB.ID(),
			SrcPath:        p,
			DstDir:         dstDir,
			ServerToServer: ServerToServerPolicy{MaxConcurrent: 2},
		})
		if err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
		tasks = append(tasks, task)
	}
	// An unrelated server pair (c -> d) must be able to run concurrently as well.
	otherSrc := filepath.Join(srcDir, "other.npz")
	writeRandomFile(t, otherSrc, 32*1024)
	otherTask, err := q.Enqueue(t.Context(), EnqueueRequest{
		Kind:           store.TaskCopy,
		SrcEndpoint:    fsC.ID(),
		DstEndpoint:    fsD.ID(),
		SrcPath:        otherSrc,
		DstDir:         dstDir,
		ServerToServer: ServerToServerPolicy{MaxConcurrent: 2},
	})
	if err != nil {
		t.Fatalf("enqueue other: %v", err)
	}

	for _, task := range tasks {
		q.WaitTask(task.ID)
		got, err := db.GetTask(task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != store.StateDone {
			t.Fatalf("task %s state=%s err=%q, want done", task.ID, got.State, got.ErrorMsg)
		}
		if got.RouteMode != store.RouteS2SPush {
			t.Fatalf("task %s fell back to %s instead of staying direct S2S", task.ID, got.RouteMode)
		}
	}
	q.WaitTask(otherTask.ID)
	if got, err := db.GetTask(otherTask.ID); err != nil || got.State != store.StateDone || got.RouteMode != store.RouteS2SPush {
		t.Fatalf("other pair task unexpected result: %+v err=%v", got, err)
	}

	prov.mu.Lock()
	peakAB := prov.peak["sftp:a->sftp:b"]
	prov.mu.Unlock()
	if peakAB > 2 {
		t.Fatalf("peak concurrent S2S tasks for a->b = %d, want <= 2", peakAB)
	}
	if peakAB < 2 {
		t.Fatalf("expected 2 concurrent S2S tasks to run in parallel, got peak %d", peakAB)
	}
}

func TestS2SQueuedTaskCancelAndDynamicLimitIncrease(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	fsA := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:a", kind: vfs.EndpointSFTP, remoteFullHash: true}
	fsB := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:b", kind: vfs.EndpointSFTP, remoteFullHash: true}

	q := NewQueue(db, func(id string) (EndpointInfo, error) {
		if id == fsA.ID() {
			return EndpointInfo{FS: fsA}, nil
		}
		return EndpointInfo{FS: fsB}, nil
	}, nil)
	release := make(chan struct{})
	started := make(chan string, 4)
	prov := &gatedS2SProvider{started: started, release: release}
	q.SetS2SProvider(prov)
	q.SetS2SMaxConcurrent(1)

	mkTask := func(name string) store.TransferTask {
		p := filepath.Join(srcDir, name)
		writeRandomFile(t, p, 16*1024)
		task, err := q.Enqueue(t.Context(), EnqueueRequest{
			Kind:           store.TaskCopy,
			SrcEndpoint:    fsA.ID(),
			DstEndpoint:    fsB.ID(),
			SrcPath:        p,
			DstDir:         dstDir,
			ServerToServer: ServerToServerPolicy{MaxConcurrent: 1},
		})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}

	t1 := mkTask("q1.bin")
	select {
	case id := <-started:
		if id != t1.ID {
			t.Fatalf("first started = %s, want %s", id, t1.ID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for t1 to start")
	}

	t2 := mkTask("q2.bin")
	t3 := mkTask("q3.bin")

	// Wait briefly to confirm t2 and t3 do not start while limit is 1.
	select {
	case id := <-started:
		t.Fatalf("task %s started despite S2S concurrency cap of 1", id)
	case <-time.After(80 * time.Millisecond):
	}

	// Cancel t2 while queued in StatePending.
	if err := q.CancelTask(t2.ID); err != nil {
		t.Fatalf("CancelTask(t2): %v", err)
	}
	if got, err := db.GetTask(t2.ID); err != nil || got.State != store.StateCanceled {
		t.Fatalf("t2 after cancel = %+v (err=%v), want canceled", got, err)
	}

	// Raising the limit dynamically to 2 must immediately wake t3 while t1 is still running.
	q.SetS2SMaxConcurrent(2)
	select {
	case id := <-started:
		if id != t3.ID {
			t.Fatalf("woken task = %s, want %s", id, t3.ID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("t3 did not wake up after SetS2SMaxConcurrent(2)")
	}

	close(release)
	q.WaitTask(t1.ID)
	q.WaitTask(t3.ID)
	for _, id := range []string{t1.ID, t3.ID} {
		if got, err := db.GetTask(id); err != nil || got.State != store.StateDone || got.RouteMode != store.RouteS2SPush {
			t.Fatalf("task %s final = %+v (err=%v), want done via S2S push", id, got, err)
		}
	}
}
