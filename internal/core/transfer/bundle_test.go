package transfer

import (
	"bytes"
	"context"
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

	sshpool "suox/internal/core/ssh"
	"suox/internal/core/store"
	"suox/internal/core/vfs"
)

type bundleMockRemoteFS struct {
	*vfs.LocalFS
	customID         string
	enableBundleDown bool
	enableBundleUp   bool
	corruptHashPath  string

	bundleDownCalls atomic.Int32
	bundleUpCalls   atomic.Int32
	openReadCalls   atomic.Int32
	openWriteCalls  atomic.Int32
	mkdirCalls      atomic.Int32
	inFlight        atomic.Int32
	maxInFlight     atomic.Int32
	readDelay       time.Duration
}

func (f *bundleMockRemoteFS) ID() string                   { return f.customID }
func (f *bundleMockRemoteFS) Kind() vfs.EndpointKind       { return vfs.EndpointSFTP }
func (f *bundleMockRemoteFS) SupportsRemoteFullHash() bool { return true }
func (f *bundleMockRemoteFS) SupportsRemoteBundleDownload() bool {
	return f.enableBundleDown
}
func (f *bundleMockRemoteFS) SupportsRemoteBundleUpload() bool {
	return f.enableBundleUp
}

func (f *bundleMockRemoteFS) MkdirAll(ctx context.Context, p string) error {
	f.mkdirCalls.Add(1)
	return f.LocalFS.MkdirAll(ctx, p)
}

func (f *bundleMockRemoteFS) OpenRead(ctx context.Context, p string, offset int64) (io.ReadCloser, error) {
	f.openReadCalls.Add(1)
	cur := f.inFlight.Add(1)
	for {
		prev := f.maxInFlight.Load()
		if cur <= prev || f.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	if f.readDelay > 0 {
		time.Sleep(f.readDelay)
	}
	rc, err := f.LocalFS.OpenRead(ctx, p, offset)
	if err != nil {
		f.inFlight.Add(-1)
		return nil, err
	}
	return &trackingReadCloser{ReadCloser: rc, onClose: func() { f.inFlight.Add(-1) }}, nil
}

func (f *bundleMockRemoteFS) OpenWriteAt(ctx context.Context, p string, perm os.FileMode) (vfs.WriteAtCloser, error) {
	f.openWriteCalls.Add(1)
	return f.LocalFS.OpenWriteAt(ctx, p, perm)
}

func (f *bundleMockRemoteFS) OpenSnapshot(ctx context.Context, p string) (vfs.SnapshotReader, os.FileInfo, error) {
	f.openReadCalls.Add(1)
	file, err := os.Open(p)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

func (f *bundleMockRemoteFS) OpenRemoteBundleDownload(ctx context.Context, remotePaths []string) (io.ReadCloser, error) {
	f.bundleDownCalls.Add(1)
	script, err := sshpool.BundleDownloadCommand("sha256sum")
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script[len("/bin/sh -c '"):len(script)-1])
	cmd.Stdin = strings.NewReader(strings.Join(remotePaths, "\n") + "\n")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	if f.corruptHashPath != "" {
		// Replace the remote hash line for corruptHashPath with an invalid digest
		// to exercise per-file verification failure and SFTP fallback.
		lines := strings.Split(string(out), "\n")
		for i, line := range lines {
			if strings.HasSuffix(line, "  "+f.corruptHashPath) || strings.HasSuffix(line, " *"+f.corruptHashPath) {
				lines[i] = strings.Repeat("0", 64) + "  " + f.corruptHashPath
			}
		}
		out = []byte(strings.Join(lines, "\n"))
	}
	return io.NopCloser(bytes.NewReader(out)), nil
}

func (f *bundleMockRemoteFS) OpenRemoteBundleUpload(ctx context.Context, remoteDir, conflictPolicy string) (io.WriteCloser, io.ReadCloser, func() error, error) {
	f.bundleUpCalls.Add(1)
	script, err := sshpool.BundleUploadCommand("sha256sum")
	if err != nil {
		return nil, nil, nil, err
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script[len("/bin/sh -c '"):len(script)-1])
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, nil, nil, err
	}
	header := fmt.Sprintf("%s\nbid%d\n%s\n", remoteDir, f.bundleUpCalls.Load(), conflictPolicy)
	if _, err := io.WriteString(stdin, header); err != nil {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, nil, nil, err
	}
	var once sync.Once
	var waitErr error
	waitFn := func() error {
		once.Do(func() {
			waitErr = cmd.Wait()
		})
		return waitErr
	}
	return stdin, stdout, waitFn, nil
}

func requireTarAndSha256(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not available")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum not available")
	}
}

func TestSmallFileBundleDownloadRegularAndSnapshotWithFallback(t *testing.T) {
	requireTarAndSha256(t)

	for _, snapshot := range []bool{false, true} {
		name := "regular"
		if snapshot {
			name = "snapshot"
		}
		t.Run(name, func(t *testing.T) {
			db, srcDir, dstDir := newTestEnv(t)
			batchDir := filepath.Join(srcDir, "Si2_001")
			subDir := filepath.Join(batchDir, "tmp", "si2.wstat.save")
			if err := os.MkdirAll(subDir, 0o755); err != nil {
				t.Fatal(err)
			}

			expected := make(map[string][]byte)
			var totalBytes int64
			for i := 0; i < 20; i++ {
				rel := filepath.Join("tmp", "si2.wstat.save", fmt.Sprintf("Q%09d.dat", i))
				data := writeRandomFile(t, filepath.Join(batchDir, rel), 34*1024)
				expected[rel] = data
				totalBytes += int64(len(data))
			}
			// Include special filename, empty file, and one large file (>256 KiB) that stays on SFTP.
			specialRel := filepath.Join("tmp", "si2.wstat.save", "note '1' 中文.dat")
			specialData := []byte("special small payload")
			if err := os.WriteFile(filepath.Join(batchDir, specialRel), specialData, 0o644); err != nil {
				t.Fatal(err)
			}
			expected[specialRel] = specialData
			totalBytes += int64(len(specialData))

			emptyRel := filepath.Join("tmp", "si2.wstat.save", "empty.dat")
			if err := os.WriteFile(filepath.Join(batchDir, emptyRel), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			expected[emptyRel] = nil

			largeRel := filepath.Join("tmp", "wfc1.dat")
			largeData := writeRandomFile(t, filepath.Join(batchDir, largeRel), 320*1024)
			expected[largeRel] = largeData
			totalBytes += int64(len(largeData))

			corruptPath := filepath.Join(batchDir, "tmp", "si2.wstat.save", "Q000000005.dat")
			remote := &bundleMockRemoteFS{
				LocalFS:          vfs.NewLocalFS(),
				customID:         "sftp:hpc",
				enableBundleDown: true,
				corruptHashPath:  corruptPath,
			}
			local := vfs.NewLocalFS()
			q := NewQueue(db, func(id string) (EndpointInfo, error) {
				if id == remote.ID() {
					return EndpointInfo{FS: remote}, nil
				}
				return EndpointInfo{FS: local}, nil
			}, nil)

			task, err := q.Enqueue(context.Background(), EnqueueRequest{
				Kind:                   store.TaskCopy,
				SrcEndpoint:            remote.ID(),
				DstEndpoint:            local.ID(),
				SrcPath:                batchDir,
				DstDir:                 dstDir,
				ConflictPolicy:         store.ConflictOverwrite,
				PreferSnapshotDownload: snapshot,
			})
			if err != nil {
				t.Fatalf("enqueue: %v", err)
			}
			q.WaitTask(task.ID)

			gotTask, err := db.GetTask(task.ID)
			if err != nil || gotTask.State != store.StateDone {
				t.Fatalf("task state=%s err=%v msg=%q", gotTask.State, err, gotTask.ErrorMsg)
			}
			if gotTask.TransferredBytes != totalBytes || gotTask.TotalBytes != totalBytes {
				t.Fatalf("bytes=%d/%d want=%d", gotTask.TransferredBytes, gotTask.TotalBytes, totalBytes)
			}
			if remote.bundleDownCalls.Load() != 1 {
				t.Fatalf("expected 1 bundle download call, got %d", remote.bundleDownCalls.Load())
			}
			// Only the 1 large file + 1 hash-corrupted fallback file should touch single-file OpenRead/OpenSnapshot.
			if reads := remote.openReadCalls.Load(); reads != 2 {
				t.Fatalf("expected exactly 2 single-file reads (1 large + 1 hash-mismatch fallback), got %d", reads)
			}

			for rel, want := range expected {
				got, err := os.ReadFile(filepath.Join(dstDir, "Si2_001", rel))
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("downloaded %s mismatch: err=%v len=%d want=%d", rel, err, len(got), len(want))
				}
			}

			items, err := db.ListItemsByTask(task.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, it := range items {
				if it.State != store.StateDone {
					t.Fatalf("item %s state=%s want done", it.RelPath, it.State)
				}
				if !it.IsDir && it.VerifyMode != store.VerifyFullSHA256 {
					t.Fatalf("item %s verify_mode=%s want full_sha256", it.RelPath, it.VerifyMode)
				}
			}
		})
	}
}

func TestSmallFileBundleDownloadHonorsSkipAndRenamePolicies(t *testing.T) {
	requireTarAndSha256(t)

	for _, policy := range []store.ConflictPolicy{store.ConflictSkip, store.ConflictRename} {
		t.Run(string(policy), func(t *testing.T) {
			db, srcDir, dstDir := newTestEnv(t)
			batchDir := filepath.Join(srcDir, "bundle_pol")
			if err := os.MkdirAll(batchDir, 0o755); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 12; i++ {
				writeRandomFile(t, filepath.Join(batchDir, fmt.Sprintf("f%02d.dat", i)), 4096)
			}
			dstRoot := filepath.Join(dstDir, "bundle_pol")
			if err := os.MkdirAll(dstRoot, 0o755); err != nil {
				t.Fatal(err)
			}
			existingTarget := filepath.Join(dstRoot, "f00.dat")
			if err := os.WriteFile(existingTarget, []byte("original-local"), 0o644); err != nil {
				t.Fatal(err)
			}

			remote := &bundleMockRemoteFS{
				LocalFS:          vfs.NewLocalFS(),
				customID:         "sftp:hpc",
				enableBundleDown: true,
			}
			local := vfs.NewLocalFS()
			q := NewQueue(db, func(id string) (EndpointInfo, error) {
				if id == remote.ID() {
					return EndpointInfo{FS: remote}, nil
				}
				return EndpointInfo{FS: local}, nil
			}, nil)

			task, err := q.Enqueue(context.Background(), EnqueueRequest{
				Kind:           store.TaskCopy,
				SrcEndpoint:    remote.ID(),
				DstEndpoint:    local.ID(),
				SrcPath:        batchDir,
				DstDir:         dstDir,
				ConflictPolicy: policy,
			})
			if err != nil {
				t.Fatal(err)
			}
			q.WaitTask(task.ID)

			gotTask, _ := db.GetTask(task.ID)
			if gotTask.State != store.StateDone {
				t.Fatalf("task state=%s msg=%q", gotTask.State, gotTask.ErrorMsg)
			}
			// Original target must NEVER be overwritten under skip or rename.
			if got, _ := os.ReadFile(existingTarget); string(got) != "original-local" {
				t.Fatalf("existing target overwritten under %s: %q", policy, string(got))
			}
			if policy == store.ConflictSkip {
				wantBytes := int64(11 * 4096)
				if gotTask.TransferredBytes != wantBytes {
					t.Fatalf("skip transferred=%d want=%d", gotTask.TransferredBytes, wantBytes)
				}
			} else {
				entries, _ := os.ReadDir(dstRoot)
				if len(entries) != 13 {
					t.Fatalf("rename should produce 13 files (12 copied + 1 original), got %d", len(entries))
				}
			}
		})
	}
}

func TestSmallFileBundleUploadVerifiesAndFallsBackCleanly(t *testing.T) {
	requireTarAndSha256(t)

	db, srcDir, dstDir := newTestEnv(t)
	batchDir := filepath.Join(srcDir, "upload_set")
	if err := os.MkdirAll(batchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	expected := make(map[string][]byte)
	var totalBytes int64
	for i := 0; i < 16; i++ {
		name := fmt.Sprintf("u%02d.dat", i)
		data := writeRandomFile(t, filepath.Join(batchDir, name), 16*1024)
		expected[name] = data
		totalBytes += int64(len(data))
	}
	largeData := writeRandomFile(t, filepath.Join(batchDir, "big.bin"), 300*1024)
	expected["big.bin"] = largeData
	totalBytes += int64(len(largeData))

	local := vfs.NewLocalFS()
	remote := &bundleMockRemoteFS{
		LocalFS:        vfs.NewLocalFS(),
		customID:       "sftp:hpc-up",
		enableBundleUp: true,
	}
	q := NewQueue(db, func(id string) (EndpointInfo, error) {
		if id == remote.ID() {
			return EndpointInfo{FS: remote}, nil
		}
		return EndpointInfo{FS: local}, nil
	}, nil)

	task, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:           store.TaskCopy,
		SrcEndpoint:    local.ID(),
		DstEndpoint:    remote.ID(),
		SrcPath:        batchDir,
		DstDir:         dstDir,
		ConflictPolicy: store.ConflictOverwrite,
	})
	if err != nil {
		t.Fatal(err)
	}
	q.WaitTask(task.ID)

	gotTask, _ := db.GetTask(task.ID)
	if gotTask.State != store.StateDone {
		t.Fatalf("upload task state=%s msg=%q", gotTask.State, gotTask.ErrorMsg)
	}
	if gotTask.TransferredBytes != totalBytes {
		t.Fatalf("transferred=%d want=%d", gotTask.TransferredBytes, totalBytes)
	}
	if remote.bundleUpCalls.Load() != 1 {
		t.Fatalf("expected 1 bundle upload call, got %d", remote.bundleUpCalls.Load())
	}
	// Only big.bin should use per-file SFTP OpenWriteAt.
	if writes := remote.openWriteCalls.Load(); writes != 1 {
		t.Fatalf("expected 1 single-file OpenWriteAt (for big.bin), got %d", writes)
	}
	for name, want := range expected {
		got, err := os.ReadFile(filepath.Join(dstDir, "upload_set", name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("uploaded %s mismatch: err=%v", name, err)
		}
		// Bundled files must not inherit the tar header's zero (1970) mtime.
		st, err := os.Stat(filepath.Join(dstDir, "upload_set", name))
		if err != nil {
			t.Fatal(err)
		}
		if age := time.Since(st.ModTime()); age > time.Hour || age < -time.Hour {
			t.Fatalf("uploaded %s has implausible mtime %v", name, st.ModTime())
		}
	}
}

func TestPlanAAdaptiveSmallFileConcurrencyAndSkippedRedundantMkdirAll(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	batchDir := filepath.Join(srcDir, "many_sftp_only")
	if err := os.MkdirAll(batchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 24; i++ {
		writeRandomFile(t, filepath.Join(batchDir, fmt.Sprintf("f%02d.dat", i)), 8*1024)
	}

	// Bundle disabled (simulates SFTP-only server): Plan A should scale workers > 6.
	srcFS := &bundleMockRemoteFS{
		LocalFS:   vfs.NewLocalFS(),
		customID:  "sftp:sftp-only-src",
		readDelay: 25 * time.Millisecond,
	}
	dstFS := &bundleMockRemoteFS{
		LocalFS:  vfs.NewLocalFS(),
		customID: "sftp:sftp-only-dst",
	}
	q := NewQueue(db, func(id string) (EndpointInfo, error) {
		if id == srcFS.ID() {
			return EndpointInfo{FS: srcFS}, nil
		}
		return EndpointInfo{FS: dstFS}, nil
	}, nil)

	task, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:           store.TaskCopy,
		SrcEndpoint:    srcFS.ID(),
		DstEndpoint:    dstFS.ID(),
		SrcPath:        batchDir,
		DstDir:         dstDir,
		ConflictPolicy: store.ConflictOverwrite,
	})
	if err != nil {
		t.Fatal(err)
	}
	q.WaitTask(task.ID)

	gotTask, _ := db.GetTask(task.ID)
	if gotTask.State != store.StateDone {
		t.Fatalf("task state=%s msg=%q", gotTask.State, gotTask.ErrorMsg)
	}
	if peak := srcFS.maxInFlight.Load(); peak <= defaultDirTransferWorkers {
		t.Fatalf("expected adaptive small-file concurrency > %d, got peak=%d", defaultDirTransferWorkers, peak)
	}
	// Phase 1 creates the single destination directory once; all 24 file workers must skip MkdirAll.
	if mkdirs := dstFS.mkdirCalls.Load(); mkdirs != 1 {
		t.Fatalf("expected exactly 1 MkdirAll for the directory (0 per file), got %d", mkdirs)
	}
}
