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

	"suox/internal/core/store"
	"suox/internal/core/vfs"
)

// setupQuarantinedMove persists a move task whose target is already published and
// whose source has already been renamed into the quarantine path.
func setupQuarantinedMove(t *testing.T) (*store.DB, store.TransferTask, string, string, string, []byte) {
	t.Helper()
	db, srcDir, dstDir := newTestEnv(t)
	src := filepath.Join(srcDir, "move.bin")
	dst := filepath.Join(dstDir, "move.bin")
	content := writeRandomFile(t, src, 2048)
	task, item := createSingleItemTask(t, db, store.TaskMove, "local", "local", src, dst, store.ConflictResume)
	if err := os.WriteFile(dst, content, 0o644); err != nil {
		t.Fatal(err)
	}
	quarantine := filepath.Join(srcDir, "move.bin.tuu-del."+item.ID)
	if err := os.Rename(src, quarantine); err != nil {
		t.Fatal(err)
	}
	item.State = store.StateQuarantiningSource
	item.QuarantinePath = quarantine
	item.VerifyMode = store.VerifyFullSHA256
	item.ExpectedDigest = ComputeBytesSHA256(content)
	if err := db.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	task.State = store.StateTransferring
	if err := db.UpdateTask(task); err != nil {
		t.Fatal(err)
	}
	return db, task, src, dst, quarantine, content
}

func TestCancelDuringQuarantineCompletesMoveInsteadOfStrandingSource(t *testing.T) {
	db, task, src, dst, quarantine, content := setupQuarantinedMove(t)
	local := vfs.NewLocalFS()
	q := NewQueue(db, func(id string) (EndpointInfo, error) {
		return EndpointInfo{FS: local}, nil
	}, nil)

	if err := q.CancelTask(task.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	it := reloadItem(t, db, task.ID)
	if it.State != store.StateDone {
		t.Fatalf("commit-phase item must finish forward recovery, got %s", it.State)
	}
	if _, err := os.Stat(quarantine); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("quarantine file must be cleaned up, stat err=%v", err)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source must not reappear after completed move, stat err=%v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != string(content) {
		t.Fatalf("published target damaged: err=%v", err)
	}
	reloaded, err := db.GetTask(task.ID)
	if err != nil || reloaded.State != store.StateCanceled {
		t.Fatalf("task state=%s err=%v; want canceled", reloaded.State, err)
	}
}

func TestCancelWithOfflineEndpointKeepsResumeEntry(t *testing.T) {
	db, task, _, _, quarantine, _ := setupQuarantinedMove(t)
	local := vfs.NewLocalFS()
	offline := true
	q := NewQueue(db, func(id string) (EndpointInfo, error) {
		if offline {
			return EndpointInfo{}, errors.New("endpoint offline")
		}
		return EndpointInfo{FS: local}, nil
	}, nil)

	if err := q.CancelTask(task.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	reloaded, err := db.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.State.IsTerminal() {
		t.Fatalf("task must stay resumable when commit recovery is blocked, got %s", reloaded.State)
	}
	it := reloadItem(t, db, task.ID)
	if it.State != store.StateQuarantiningSource {
		t.Fatalf("commit intent must be preserved, got %s", it.State)
	}
	if _, err := os.Stat(quarantine); err != nil {
		t.Fatalf("quarantined source must be preserved while blocked: %v", err)
	}

	offline = false
	if err := q.ResumeTask(task.ID); err != nil {
		t.Fatalf("resume: %v", err)
	}
	q.WaitTask(task.ID)
	it = reloadItem(t, db, task.ID)
	if it.State != store.StateDone {
		t.Fatalf("resume must finish recovery, got %s", it.State)
	}
	if _, err := os.Stat(quarantine); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("quarantine must be cleaned after recovery, err=%v", err)
	}
}

type hostileListFS struct {
	vfs.FileSystem
	names []string
}

func (h *hostileListFS) List(ctx context.Context, dir string) ([]vfs.Entry, error) {
	entries := make([]vfs.Entry, 0, len(h.names))
	for _, n := range h.names {
		entries = append(entries, vfs.Entry{Name: n, Path: h.Join(dir, n), Size: 1})
	}
	return entries, nil
}

func TestEnqueueRejectsUnsafeServerEntryNames(t *testing.T) {
	for _, name := range []string{"..", ".", "a/b", "..\\evil", "x\x00y", ""} {
		db, srcDir, dstDir := newTestEnv(t)
		local := vfs.NewLocalFS()
		hostile := &hostileListFS{FileSystem: local, names: []string{name}}
		q := NewQueue(db, func(id string) (EndpointInfo, error) {
			if id == "src" {
				return EndpointInfo{FS: hostile}, nil
			}
			return EndpointInfo{FS: local}, nil
		}, nil)
		_, err := q.Enqueue(context.Background(), EnqueueRequest{
			Kind:        store.TaskCopy,
			SrcEndpoint: "src",
			DstEndpoint: "dst",
			SrcPath:     srcDir,
			DstDir:      dstDir,
		})
		if err == nil || !strings.Contains(err.Error(), "unsafe entry name") {
			t.Fatalf("name %q: expected unsafe-name rejection, got %v", name, err)
		}
	}
}

func TestEnqueueAcceptsNormalEntryNames(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	writeRandomFile(t, filepath.Join(srcDir, "normal.bin"), 16)
	local := vfs.NewLocalFS()
	q := NewQueue(db, func(id string) (EndpointInfo, error) {
		return EndpointInfo{FS: local}, nil
	}, nil)
	task, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:        store.TaskCopy,
		SrcEndpoint: "src",
		DstEndpoint: "dst",
		SrcPath:     srcDir,
		DstDir:      dstDir,
	})
	if err != nil {
		t.Fatalf("normal listing must enqueue: %v", err)
	}
	q.WaitTask(task.ID)
}
func TestSkippedCopyDoesNotCountBytesAsTransferred(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	src := filepath.Join(srcDir, "skip.bin")
	dst := filepath.Join(dstDir, "skip.bin")
	content := writeRandomFile(t, src, 4096)
	if err := os.WriteFile(dst, content, 0o644); err != nil {
		t.Fatal(err)
	}
	task, _ := createSingleItemTask(t, db, store.TaskCopy, "local", "local", src, dst, store.ConflictSkip)
	local := vfs.NewLocalFS()
	q := NewQueue(db, func(id string) (EndpointInfo, error) {
		return EndpointInfo{FS: local}, nil
	}, nil)

	q.runTask(context.Background(), task.ID)

	reloaded, err := db.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.State != store.StateDone {
		t.Fatalf("task state = %s, want done", reloaded.State)
	}
	if reloaded.TransferredBytes != 0 {
		t.Fatalf("skipped copy reported %d transferred bytes, want 0", reloaded.TransferredBytes)
	}
	if reloaded.TotalBytes != 4096 {
		t.Fatalf("total bytes = %d, want 4096", reloaded.TotalBytes)
	}
	it := reloadItem(t, db, task.ID)
	if !it.Skipped {
		t.Fatalf("item not flagged skipped: %+v", it)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != string(content) {
		t.Fatalf("existing target modified by skip: err=%v", err)
	}
}

type concurrencyProbeFS struct {
	*vfs.LocalFS
	customID    string
	kind        vfs.EndpointKind
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	sampleCalls atomic.Int32
	readDelay   time.Duration
}

func (f *concurrencyProbeFS) ID() string             { return f.customID }
func (f *concurrencyProbeFS) Kind() vfs.EndpointKind { return f.kind }

func (f *concurrencyProbeFS) OpenRead(ctx context.Context, p string, offset int64) (io.ReadCloser, error) {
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

func (f *concurrencyProbeFS) SampleHash(ctx context.Context, p string, size int64) (string, error) {
	f.sampleCalls.Add(1)
	return f.LocalFS.SampleHash(ctx, p, size)
}

type trackingReadCloser struct {
	io.ReadCloser
	onClose func()
	closed  atomic.Bool
}

func (t *trackingReadCloser) Close() error {
	if t.closed.CompareAndSwap(false, true) && t.onClose != nil {
		t.onClose()
	}
	return t.ReadCloser.Close()
}

func TestDirectoryTransferRunsFilesConcurrentlyAndSkipsSmallPreSample(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	batchDir := filepath.Join(srcDir, "many_small")
	if err := os.MkdirAll(filepath.Join(batchDir, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}

	expected := make(map[string][]byte)
	var totalBytes int64
	for i := 0; i < 12; i++ {
		rel := fmt.Sprintf("nested/wfc%02d.dat", i)
		data := writeRandomFile(t, filepath.Join(batchDir, rel), 16*1024)
		expected[rel] = data
		totalBytes += int64(len(data))
	}

	srcFS := &concurrencyProbeFS{
		LocalFS:   vfs.NewLocalFS(),
		customID:  "sftp:cluster",
		kind:      vfs.EndpointSFTP,
		readDelay: 25 * time.Millisecond,
	}
	dstFS := vfs.NewLocalFS()
	q := NewQueue(db, func(id string) (EndpointInfo, error) {
		if id == srcFS.ID() {
			return EndpointInfo{FS: srcFS}, nil
		}
		return EndpointInfo{FS: dstFS}, nil
	}, nil)
	q.FileWorkers = 4

	task, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:           store.TaskCopy,
		SrcEndpoint:    srcFS.ID(),
		DstEndpoint:    dstFS.ID(),
		SrcPath:        batchDir,
		DstDir:         dstDir,
		ConflictPolicy: store.ConflictOverwrite,
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	q.WaitTask(task.ID)

	reloaded, err := db.GetTask(task.ID)
	if err != nil || reloaded.State != store.StateDone {
		t.Fatalf("task state=%s err=%v msg=%q", reloaded.State, err, reloaded.ErrorMsg)
	}
	if reloaded.TransferredBytes != totalBytes || reloaded.TotalBytes != totalBytes {
		t.Fatalf("bytes mismatch: transferred=%d total=%d want=%d", reloaded.TransferredBytes, reloaded.TotalBytes, totalBytes)
	}
	if maxConc := srcFS.maxInFlight.Load(); maxConc < 2 {
		t.Fatalf("expected concurrent directory file reads (>= 2 in flight), got max=%d", maxConc)
	}
	if samples := srcFS.sampleCalls.Load(); samples != 0 {
		t.Fatalf("expected 0 pre-transfer SampleHash reads for fresh small copies, got %d", samples)
	}
	for rel, want := range expected {
		got, err := os.ReadFile(filepath.Join(dstDir, "many_small", rel))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("copied file %s mismatch: err=%v", rel, err)
		}
	}
}

func TestTaskProgressAggregatorPreservesConcurrentSnapshotGrowth(t *testing.T) {
	var last ProgressEvent
	agg := newTaskProgressAggregator("t1", store.RouteSFTP, 100, 0, func(ev ProgressEvent) {
		last = ev
	})
	// Two files grow concurrently while in-flight (+20 and +30 => total 150).
	agg.AdjustTotal(20)
	agg.AdjustTotal(30)
	agg.UpdateItem("a", 70, store.RouteSFTP, store.StateTransferring)
	agg.UpdateItem("b", 40, store.RouteSFTP, store.StateTransferring)
	// Finishing item "a" must not clobber the +30 growth already recorded for in-flight item "b".
	agg.FinishItem("a", 70, false, store.RouteSFTP)
	agg.mu.Lock()
	agg.lastEmitAt = time.Time{}
	agg.emitLocked(store.StateTransferring, true)
	agg.mu.Unlock()
	if last.TotalBytes != 150 || last.TransferredBytes != 110 {
		t.Fatalf("unexpected progress after FinishItem: transferred=%d total=%d (want 110/150)", last.TransferredBytes, last.TotalBytes)
	}
}

func TestReconcileAndReconnectRespectExternallyRunningTasks(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)

	srcA := filepath.Join(srcDir, "owned_elsewhere.bin")
	dstA := filepath.Join(dstDir, "owned_elsewhere.bin")
	writeRandomFile(t, srcA, 16*1024)

	srcB := filepath.Join(srcDir, "orphaned.bin")
	dstB := filepath.Join(dstDir, "orphaned.bin")
	writeRandomFile(t, srcB, 16*1024)

	localFS := vfs.NewLocalFS()
	remoteFS := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:r1", kind: vfs.EndpointSFTP, remoteFullHash: true}
	resolver := func(id string) (EndpointInfo, error) {
		if id == "local" {
			return EndpointInfo{FS: localFS}, nil
		}
		return EndpointInfo{FS: remoteFS}, nil
	}

	taskA, itemA := createSingleItemTask(t, db, store.TaskCopy, "local", "sftp:r1", srcA, dstA, store.ConflictResume)
	taskA.State = store.StateTransferring
	if err := db.UpdateTask(taskA); err != nil {
		t.Fatal(err)
	}
	itemA.State = store.StateTransferring
	if err := db.UpsertItem(itemA); err != nil {
		t.Fatal(err)
	}

	taskB, itemB := createSingleItemTask(t, db, store.TaskCopy, "local", "sftp:r1", srcB, dstB, store.ConflictResume)
	taskB.State = store.StateTransferring
	if err := db.UpdateTask(taskB); err != nil {
		t.Fatal(err)
	}
	itemB.State = store.StateTransferring
	if err := db.UpsertItem(itemB); err != nil {
		t.Fatal(err)
	}

	q := NewQueue(db, resolver, nil)
	q.SetExternalRunningProvider(func() map[string]ProgressEvent {
		return map[string]ProgressEvent{
			taskA.ID: {TaskID: taskA.ID, State: store.StateTransferring, TransferredBytes: 8192, TotalBytes: 16384},
		}
	})

	// Startup reconcile leaves externally-running taskA untouched, while pausing orphaned taskB.
	if err := q.ReconcileStaleTasksOnStartup(); err != nil {
		t.Fatalf("ReconcileStaleTasksOnStartup: %v", err)
	}
	gotA, _ := db.GetTask(taskA.ID)
	if gotA.State != store.StateTransferring {
		t.Fatalf("externally-running taskA must remain transferring, got %s", gotA.State)
	}
	gotB, _ := db.GetTask(taskB.ID)
	if gotB.State != store.StatePaused {
		t.Fatalf("orphaned taskB must be reconciled to paused, got %s", gotB.State)
	}

	// Reconnect auto-resume must NOT hijack taskA while it is running in another window.
	if resumed := q.ResumeTasksForEndpoint("sftp:r1"); resumed != 0 {
		t.Fatalf("ResumeTasksForEndpoint must skip externally-running taskA, resumed=%d", resumed)
	}
	if q.IsRunning(taskA.ID) {
		t.Fatalf("taskA must not be started locally while owned externally")
	}

	// Direct ResumeTask must also no-op while taskA is externally running.
	if err := q.ResumeTask(taskA.ID); err != nil {
		t.Fatalf("ResumeTask on externally-running taskA: %v", err)
	}
	if q.IsRunning(taskA.ID) {
		t.Fatalf("taskA must remain unstarted locally while owned externally")
	}

	// Conditional reconcile does not clobber a task that concurrently transitioned to done.
	taskA.State = store.StateDone
	if err := db.UpdateTask(taskA); err != nil {
		t.Fatal(err)
	}
	updated, err := db.ReconcileTaskToPaused(taskA.ID, store.StateTransferring, gotA.UpdatedAt, "stale")
	if err != nil {
		t.Fatalf("ReconcileTaskToPaused: %v", err)
	}
	if updated {
		t.Fatalf("ReconcileTaskToPaused must not overwrite a concurrently completed task")
	}
	finalA, _ := db.GetTask(taskA.ID)
	if finalA.State != store.StateDone {
		t.Fatalf("expected taskA to remain done, got %s", finalA.State)
	}
}
