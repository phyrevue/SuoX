package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tuu-sftp/internal/core/store"
	"tuu-sftp/internal/core/vfs"
)

type perfRemoteFS struct {
	*vfs.LocalFS
	customID       string
	remoteFullHash bool
	onCopyRemote   func(src, dst string) error

	sampleHashCalls atomic.Int32
	fullHashCalls   atomic.Int32
	remoteHashCalls atomic.Int32
	openReadCalls   atomic.Int32
	fileIDCalls     atomic.Int32
	copyRemoteCalls atomic.Int32
	activeCopies    atomic.Int32
	peakCopies      atomic.Int32
}

func (f *perfRemoteFS) ID() string                   { return f.customID }
func (f *perfRemoteFS) Kind() vfs.EndpointKind       { return vfs.EndpointSFTP }
func (f *perfRemoteFS) SupportsRemoteFullHash() bool { return f.remoteFullHash }
func (f *perfRemoteFS) SupportsRemoteCopy() bool     { return true }

func (f *perfRemoteFS) OpenRead(ctx context.Context, p string, offset int64) (io.ReadCloser, error) {
	f.openReadCalls.Add(1)
	return f.LocalFS.OpenRead(ctx, p, offset)
}

func (f *perfRemoteFS) SampleHash(ctx context.Context, p string, size int64) (string, error) {
	f.sampleHashCalls.Add(1)
	return f.LocalFS.SampleHash(ctx, p, size)
}

func (f *perfRemoteFS) FullHash(ctx context.Context, p string) (string, error) {
	f.fullHashCalls.Add(1)
	return f.LocalFS.FullHash(ctx, p)
}

func (f *perfRemoteFS) RemoteFullHash(ctx context.Context, p string) (string, error) {
	f.remoteHashCalls.Add(1)
	return f.LocalFS.FullHash(ctx, p)
}

func (f *perfRemoteFS) FileID(ctx context.Context, p string) (string, error) {
	f.fileIDCalls.Add(1)
	st, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%d", st.Size(), st.ModTime().UnixNano()), nil
}

func (f *perfRemoteFS) CopyRemote(ctx context.Context, src, dst string) error {
	f.copyRemoteCalls.Add(1)
	cur := f.activeCopies.Add(1)
	for {
		peak := f.peakCopies.Load()
		if cur <= peak || f.peakCopies.CompareAndSwap(peak, cur) {
			break
		}
	}
	defer f.activeCopies.Add(-1)

	if f.onCopyRemote != nil {
		return f.onCopyRemote(src, dst)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

func TestSameServerCopyZeroClientReadsAndNoHashByDefault(t *testing.T) {
	t.Run("default skips client sample hash and remote full hash", func(t *testing.T) {
		db, srcDir, dstDir := newTestEnv(t)
		srcPath := filepath.Join(srcDir, "calc.dat")
		orig := writeRandomFile(t, srcPath, 512*1024)

		remote := &perfRemoteFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:hpc-1", remoteFullHash: true}
		q := NewQueue(db, func(id string) (EndpointInfo, error) {
			if id == remote.ID() {
				return EndpointInfo{FS: remote}, nil
			}
			return EndpointInfo{}, fmt.Errorf("unexpected endpoint %s", id)
		}, nil)

		task, err := q.Enqueue(context.Background(), EnqueueRequest{
			Kind:           store.TaskCopy,
			SrcEndpoint:    remote.ID(),
			DstEndpoint:    remote.ID(),
			SrcPath:        srcPath,
			DstDir:         dstDir,
			ConflictPolicy: store.ConflictOverwrite,
		})
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		q.WaitTask(task.ID)

		gotTask, _ := db.GetTask(task.ID)
		if gotTask.State != store.StateDone || gotTask.RouteMode != store.RouteSameHostCopy {
			t.Fatalf("task = %+v", gotTask)
		}
		item := reloadItem(t, db, task.ID)
		if item.VerifyMode != store.VerifyServerCopy {
			t.Fatalf("verifyMode = %s, want %s", item.VerifyMode, store.VerifyServerCopy)
		}
		if remote.copyRemoteCalls.Load() != 1 {
			t.Fatalf("copyRemoteCalls = %d, want 1", remote.copyRemoteCalls.Load())
		}
		if remote.sampleHashCalls.Load() != 0 || remote.fullHashCalls.Load() != 0 ||
			remote.remoteHashCalls.Load() != 0 || remote.openReadCalls.Load() != 0 ||
			remote.fileIDCalls.Load() != 0 {
			t.Fatalf("unexpected extra I/O on default server copy: sample=%d full=%d remoteHash=%d openRead=%d fileID=%d",
				remote.sampleHashCalls.Load(), remote.fullHashCalls.Load(), remote.remoteHashCalls.Load(),
				remote.openReadCalls.Load(), remote.fileIDCalls.Load())
		}
		dstData, err := os.ReadFile(filepath.Join(dstDir, "calc.dat"))
		if err != nil || !bytes.Equal(dstData, orig) {
			t.Fatalf("copied data mismatch: err=%v", err)
		}
		assertNoStagingResidue(t, dstDir)
	})

	t.Run("SftpCopyFullHash opts in to single remote SHA-256 verification", func(t *testing.T) {
		db, srcDir, dstDir := newTestEnv(t)
		srcPath := filepath.Join(srcDir, "verified.dat")
		orig := writeRandomFile(t, srcPath, 256*1024)

		remote := &perfRemoteFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:hpc-2", remoteFullHash: true}
		q := NewQueue(db, func(id string) (EndpointInfo, error) {
			return EndpointInfo{
				FS:   remote,
				Site: store.Site{ID: "hpc-2", SftpCopyFullHash: true},
			}, nil
		}, nil)

		task, err := q.Enqueue(context.Background(), EnqueueRequest{
			Kind:           store.TaskCopy,
			SrcEndpoint:    remote.ID(),
			DstEndpoint:    remote.ID(),
			SrcPath:        srcPath,
			DstDir:         dstDir,
			ConflictPolicy: store.ConflictOverwrite,
		})
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		q.WaitTask(task.ID)

		gotTask, _ := db.GetTask(task.ID)
		if gotTask.State != store.StateDone || gotTask.RouteMode != store.RouteSameHostCopy {
			t.Fatalf("task = %+v", gotTask)
		}
		item := reloadItem(t, db, task.ID)
		if item.VerifyMode != store.VerifyRemoteSHA256 {
			t.Fatalf("verifyMode = %s, want %s", item.VerifyMode, store.VerifyRemoteSHA256)
		}
		if remote.sampleHashCalls.Load() != 0 || remote.openReadCalls.Load() != 0 {
			t.Fatalf("expected 0 local reads/sample hashes, got sample=%d openRead=%d",
				remote.sampleHashCalls.Load(), remote.openReadCalls.Load())
		}
		// 1 for source snapshot, 1 for post-copy source digest, 1 for stage digest (no duplicate commit re-hash).
		if remote.remoteHashCalls.Load() != 3 {
			t.Fatalf("remoteHashCalls = %d, want 3", remote.remoteHashCalls.Load())
		}
		dstData, err := os.ReadFile(filepath.Join(dstDir, "verified.dat"))
		if err != nil || !bytes.Equal(dstData, orig) {
			t.Fatalf("copied data mismatch: err=%v", err)
		}
		assertNoStagingResidue(t, dstDir)
	})

	t.Run("detects source modified during server copy", func(t *testing.T) {
		db, srcDir, dstDir := newTestEnv(t)
		srcPath := filepath.Join(srcDir, "mutating.dat")
		writeRandomFile(t, srcPath, 64*1024)

		remote := &perfRemoteFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:hpc-3", remoteFullHash: true}
		remote.onCopyRemote = func(src, dst string) error {
			data, err := os.ReadFile(src)
			if err != nil {
				return err
			}
			if err := os.WriteFile(dst, data, 0o644); err != nil {
				return err
			}
			// Simulate source file being appended while cp was running.
			return os.WriteFile(src, append(data, []byte("extra-bytes")...), 0o644)
		}
		q := NewQueue(db, func(id string) (EndpointInfo, error) {
			return EndpointInfo{FS: remote}, nil
		}, nil)

		task, err := q.Enqueue(context.Background(), EnqueueRequest{
			Kind:           store.TaskCopy,
			SrcEndpoint:    remote.ID(),
			DstEndpoint:    remote.ID(),
			SrcPath:        srcPath,
			DstDir:         dstDir,
			ConflictPolicy: store.ConflictOverwrite,
		})
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		q.WaitTask(task.ID)

		item := reloadItem(t, db, task.ID)
		if item.State != store.StateFailed || !strings.Contains(item.ErrorMsg, ErrSourceModified.Error()) {
			t.Fatalf("expected source modified failure, got %+v", item)
		}
		if _, err := os.Stat(filepath.Join(dstDir, "mutating.dat")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("mutated copy must not be published: %v", err)
		}
	})
}

func TestSameServerCopyDirectoryRunsInParallel(t *testing.T) {
	db, srcRoot, dstRoot := newTestEnv(t)
	srcDir := filepath.Join(srcRoot, "job-run")
	if err := os.MkdirAll(filepath.Join(srcDir, "nested", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	expected := make(map[string][]byte)
	for i := 0; i < 8; i++ {
		rel := fmt.Sprintf("file-%02d.bin", i)
		if i >= 4 {
			rel = filepath.Join("nested", rel)
		}
		expected[rel] = writeRandomFile(t, filepath.Join(srcDir, rel), 32*1024)
	}

	remote := &perfRemoteFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:hpc-dir", remoteFullHash: true}
	remote.onCopyRemote = func(src, dst string) error {
		time.Sleep(35 * time.Millisecond)
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o644)
	}
	q := NewQueue(db, func(id string) (EndpointInfo, error) {
		return EndpointInfo{FS: remote}, nil
	}, nil)

	task, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:           store.TaskCopy,
		SrcEndpoint:    remote.ID(),
		DstEndpoint:    remote.ID(),
		SrcPath:        srcDir,
		DstDir:         dstRoot,
		ConflictPolicy: store.ConflictOverwrite,
	})
	if err != nil {
		t.Fatalf("enqueue dir copy: %v", err)
	}
	q.WaitTask(task.ID)

	gotTask, _ := db.GetTask(task.ID)
	if gotTask.State != store.StateDone || gotTask.RouteMode != store.RouteSameHostCopy {
		t.Fatalf("dir copy task = %+v", gotTask)
	}
	if peak := remote.peakCopies.Load(); peak < 2 || peak > 4 {
		t.Fatalf("expected parallel server-side copies (2..4), got peak=%d", peak)
	}
	if remote.sampleHashCalls.Load() != 0 || remote.remoteHashCalls.Load() != 0 || remote.openReadCalls.Load() != 0 {
		t.Fatalf("unexpected client/hash I/O during dir server copy: sample=%d remoteHash=%d openRead=%d",
			remote.sampleHashCalls.Load(), remote.remoteHashCalls.Load(), remote.openReadCalls.Load())
	}

	dstDir := filepath.Join(dstRoot, "job-run")
	if st, err := os.Stat(filepath.Join(dstDir, "nested", "empty")); err != nil || !st.IsDir() {
		t.Fatalf("expected empty subdir preserved: %v", err)
	}
	for rel, want := range expected {
		got, err := os.ReadFile(filepath.Join(dstDir, rel))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("mismatch for %s: err=%v", rel, err)
		}
	}
	assertNoStagingResidue(t, dstDir)
	assertNoStagingResidue(t, filepath.Join(dstDir, "nested"))
}

type countingSnapshotFS struct {
	*snapshotTestFS
	remoteHashCalls atomic.Int32
	readAtBytes     atomic.Int64
}

func (c *countingSnapshotFS) SupportsRemoteFullHash() bool { return true }

func (c *countingSnapshotFS) RemoteFullHash(ctx context.Context, path string) (string, error) {
	c.remoteHashCalls.Add(1)
	return vfs.NewLocalFS().FullHash(ctx, path)
}

func (c *countingSnapshotFS) OpenSnapshot(ctx context.Context, path string) (vfs.SnapshotReader, os.FileInfo, error) {
	reader, info, err := c.snapshotTestFS.OpenSnapshot(ctx, path)
	if err != nil {
		return nil, nil, err
	}
	return &countingSnapshotReader{SnapshotReader: reader, total: &c.readAtBytes}, info, nil
}

type countingSnapshotReader struct {
	vfs.SnapshotReader
	total *atomic.Int64
}

func (r *countingSnapshotReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := r.SnapshotReader.ReadAt(p, off)
	if n > 0 {
		r.total.Add(int64(n))
	}
	return n, err
}

func TestSnapshotDownloadUsesRemoteHashFastPathWithoutSecondDownload(t *testing.T) {
	t.Run("unchanged remote file downloads exactly once", func(t *testing.T) {
		db, srcDir, dstDir := newTestEnv(t)
		const fileSize = 512 * 1024
		remotePath := filepath.Join(srcDir, "output.bin")
		want := writeRandomFile(t, remotePath, fileSize)

		remote := &countingSnapshotFS{snapshotTestFS: newSnapshotSFTP(t)}
		local := vfs.NewLocalFS()
		q := NewQueue(db, func(id string) (EndpointInfo, error) {
			if id == remote.ID() {
				return EndpointInfo{FS: remote}, nil
			}
			return EndpointInfo{FS: local}, nil
		}, nil)

		task, err := q.Enqueue(context.Background(), EnqueueRequest{
			Kind:             store.TaskCopy,
			SnapshotDownload: true,
			SrcEndpoint:      remote.ID(),
			DstEndpoint:      local.ID(),
			SrcPath:          remotePath,
			DstDir:           dstDir,
			ConflictPolicy:   store.ConflictOverwrite,
		})
		if err != nil {
			t.Fatalf("enqueue snapshot: %v", err)
		}
		q.WaitTask(task.ID)

		gotTask, _ := db.GetTask(task.ID)
		if gotTask.State != store.StateDone {
			t.Fatalf("snapshot task = %+v", gotTask)
		}
		if remote.readAtBytes.Load() != fileSize {
			t.Fatalf("ReadAt transferred %d bytes, want single-pass %d bytes", remote.readAtBytes.Load(), fileSize)
		}
		if remote.remoteHashCalls.Load() != 1 {
			t.Fatalf("remoteHashCalls = %d, want 1", remote.remoteHashCalls.Load())
		}
		got, err := os.ReadFile(gotTask.DstPath)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("downloaded snapshot mismatch: err=%v", err)
		}
	})

	t.Run("same-second in-place mutation still fails with ErrSnapshotChanged", func(t *testing.T) {
		db, srcDir, dstDir := newTestEnv(t)
		remotePath := filepath.Join(srcDir, "live.csv")
		initial := bytes.Repeat([]byte("A"), 128*1024)
		mutated := bytes.Repeat([]byte("B"), 128*1024)
		if err := os.WriteFile(remotePath, initial, 0o600); err != nil {
			t.Fatal(err)
		}
		fixedTime := time.Now().Truncate(time.Second)
		_ = os.Chtimes(remotePath, fixedTime, fixedTime)

		base := newSnapshotSFTP(t)
		base.onRead = func() error {
			if err := os.WriteFile(remotePath, mutated, 0o600); err != nil {
				return err
			}
			// Keep identical mtime & size to prove RemoteFullHash catches same-second in-place edits.
			return os.Chtimes(remotePath, fixedTime, fixedTime)
		}
		remote := &countingSnapshotFS{snapshotTestFS: base}
		local := vfs.NewLocalFS()
		q := NewQueue(db, func(id string) (EndpointInfo, error) {
			if id == remote.ID() {
				return EndpointInfo{FS: remote}, nil
			}
			return EndpointInfo{FS: local}, nil
		}, nil)

		task, err := q.Enqueue(context.Background(), EnqueueRequest{
			Kind:             store.TaskCopy,
			SnapshotDownload: true,
			SrcEndpoint:      remote.ID(),
			DstEndpoint:      local.ID(),
			SrcPath:          remotePath,
			DstDir:           dstDir,
			ConflictPolicy:   store.ConflictOverwrite,
		})
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		q.WaitTask(task.ID)

		item := reloadItem(t, db, task.ID)
		if item.State != store.StateFailed || !strings.Contains(item.ErrorMsg, ErrSnapshotChanged.Error()) {
			t.Fatalf("expected ErrSnapshotChanged, got %+v", item)
		}
	})
}

func TestChunkedCopyAvoidsRedundantSourceAndStageHashes(t *testing.T) {
	t.Run("fresh copy streams source hash and hashes stage once", func(t *testing.T) {
		db, srcDir, dstDir := newTestEnv(t)
		srcPath := filepath.Join(srcDir, "upload.bin")
		orig := writeRandomFile(t, srcPath, 512*1024)

		srcFS := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "local", kind: vfs.EndpointLocal, remoteFullHash: true}
		dstFS := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:dst", kind: vfs.EndpointSFTP, remoteFullHash: true}

		task, item := createSingleItemTask(t, db, store.TaskCopy, srcFS.ID(), dstFS.ID(), srcPath, filepath.Join(dstDir, "upload.bin"), store.ConflictOverwrite)
		resolve := func(id string) (EndpointInfo, error) {
			if id == srcFS.ID() {
				return EndpointInfo{FS: srcFS}, nil
			}
			return EndpointInfo{FS: dstFS}, nil
		}
		eng := NewEngine(db, resolve, nil)
		res, err := eng.ExecuteItem(context.Background(), task, item)
		if err != nil || res.State != store.StateDone {
			t.Fatalf("ExecuteItem = %+v, err=%v", res, err)
		}
		if res.VerifyMode != store.VerifyFullSHA256 {
			t.Fatalf("verifyMode = %s, want %s", res.VerifyMode, store.VerifyFullSHA256)
		}
		if srcFS.fullHashCalls.Load() != 0 {
			t.Fatalf("expected 0 post-transfer FullHash calls on source (streamed during read), got %d", srcFS.fullHashCalls.Load())
		}
		if dstFS.fullHashCalls.Load() != 1 {
			t.Fatalf("expected exactly 1 stage FullHash call (no duplicate re-hash in commit), got %d", dstFS.fullHashCalls.Load())
		}
		got, err := os.ReadFile(filepath.Join(dstDir, "upload.bin"))
		if err != nil || !bytes.Equal(got, orig) {
			t.Fatalf("uploaded file mismatch: err=%v", err)
		}
	})

	t.Run("crash recovery in StateCommitting still re-verifies stage", func(t *testing.T) {
		db, srcDir, dstDir := newTestEnv(t)
		srcPath := filepath.Join(srcDir, "crash.bin")
		writeRandomFile(t, srcPath, 128*1024)

		srcFS := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "local", kind: vfs.EndpointLocal, remoteFullHash: true}
		dstFS := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:dst", kind: vfs.EndpointSFTP, remoteFullHash: true}

		task, item := createSingleItemTask(t, db, store.TaskCopy, srcFS.ID(), dstFS.ID(), srcPath, filepath.Join(dstDir, "crash.bin"), store.ConflictOverwrite)
		resolve := func(id string) (EndpointInfo, error) {
			if id == srcFS.ID() {
				return EndpointInfo{FS: srcFS}, nil
			}
			return EndpointInfo{FS: dstFS}, nil
		}
		crashErr := errors.New("simulated crash before publish")
		eng := NewEngine(db, resolve, nil)
		eng.Faults = &FaultHooks{
			OnBeforePublish: func(store.TransferItem) error { return crashErr },
		}
		_, err := eng.ExecuteItem(context.Background(), task, item)
		if !errors.Is(err, crashErr) {
			t.Fatalf("expected simulated crash, got %v", err)
		}

		// Tamper with stage file while app is "restarting".
		persisted := reloadItem(t, db, task.ID)
		if persisted.State != store.StateCommitting {
			t.Fatalf("expected StateCommitting after crash, got %s", persisted.State)
		}
		corrupted := bytes.Repeat([]byte("X"), int(persisted.SourceSize))
		if err := os.WriteFile(persisted.StagePath, corrupted, 0o644); err != nil {
			t.Fatal(err)
		}

		// Resume without fault injector: recovery MUST re-verify stage and reject tampered bytes.
		eng.Faults = nil
		res, err := eng.ExecuteItem(context.Background(), task, persisted)
		if !errors.Is(err, ErrVerifyMismatch) || res.State != store.StateCommitting || !strings.Contains(res.ErrorMsg, ErrVerifyMismatch.Error()) {
			t.Fatalf("expected crash recovery to catch tampered stage, got res=%+v err=%v", res, err)
		}
		if _, statErr := os.Stat(filepath.Join(dstDir, "crash.bin")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("tampered stage must not be published: %v", statErr)
		}
	})
}

func assertNoStagingResidue(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".tuu-copy.") || strings.Contains(entry.Name(), ".tuu-part.") {
			t.Fatalf("leftover staging artifact in %s: %s", dir, entry.Name())
		}
	}
}
