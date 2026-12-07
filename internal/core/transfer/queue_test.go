package transfer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuu-sftp/internal/core/store"
	"tuu-sftp/internal/core/vfs"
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
