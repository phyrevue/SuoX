package transfer

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"tuu-sftp/internal/core/store"
	"tuu-sftp/internal/core/vfs"
)

// mockFS wraps LocalFS to simulate SFTP-only servers, missing PosixRename, EXDEV->SSH_FX_FAILURE, etc.
type mockFS struct {
	*vfs.LocalFS
	customID             string
	kind                 vfs.EndpointKind
	remoteFullHash       bool
	disableAtomicReplace bool
	failRenameWith       error
	fullHashCalls        atomic.Int32
}

func (m *mockFS) ID() string                   { return m.customID }
func (m *mockFS) Kind() vfs.EndpointKind       { return m.kind }
func (m *mockFS) SupportsRemoteFullHash() bool { return m.remoteFullHash }

func (m *mockFS) AtomicReplace(ctx context.Context, oldPath, newPath string) error {
	if m.disableAtomicReplace {
		return vfs.ErrUnsupported
	}
	if m.failRenameWith != nil {
		return m.failRenameWith
	}
	return m.LocalFS.AtomicReplace(ctx, oldPath, newPath)
}

func (m *mockFS) RenameNoReplace(ctx context.Context, oldPath, newPath string) error {
	if m.failRenameWith != nil {
		return m.failRenameWith
	}
	return m.LocalFS.RenameNoReplace(ctx, oldPath, newPath)
}

func (m *mockFS) FullHash(ctx context.Context, p string) (string, error) {
	m.fullHashCalls.Add(1)
	return m.LocalFS.FullHash(ctx, p)
}

func newTestEnv(t *testing.T) (*store.DB, string, string) {
	t.Helper()
	tmp := t.TempDir()
	db, err := store.Open(filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	srcDir := filepath.Join(tmp, "src")
	dstDir := filepath.Join(tmp, "dst")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return db, srcDir, dstDir
}

func writeRandomFile(t *testing.T, p string, size int) []byte {
	t.Helper()
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	return buf
}

func createSingleItemTask(t *testing.T, db *store.DB, kind store.TaskKind, srcEp, dstEp, srcPath, dstPath string, policy store.ConflictPolicy) (store.TransferTask, store.TransferItem) {
	t.Helper()
	taskID := uuid.NewString()
	itemID := uuid.NewString()
	st, err := os.Stat(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	task := store.TransferTask{
		ID:             taskID,
		Kind:           kind,
		SrcEndpoint:    srcEp,
		DstEndpoint:    dstEp,
		SrcPath:        srcPath,
		DstPath:        dstPath,
		ConflictPolicy: policy,
		RouteMode:      store.RouteSFTP,
		State:          store.StatePending,
		TotalBytes:     st.Size(),
	}
	if err := db.CreateTask(task); err != nil {
		t.Fatal(err)
	}
	item := store.TransferItem{
		ID:             itemID,
		TaskID:         taskID,
		RelPath:        filepath.Base(srcPath),
		SrcPath:        srcPath,
		DstPath:        dstPath,
		State:          store.StatePending,
		SourceSize:     st.Size(),
		ConflictPolicy: policy,
		RouteMode:      store.RouteSFTP,
	}
	if err := db.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	return task, item
}

func reloadItem(t *testing.T, db *store.DB, taskID string) store.TransferItem {
	t.Helper()
	items, err := db.ListItemsByTask(taskID)
	if err != nil || len(items) != 1 {
		t.Fatalf("reload item failed: err=%v len=%d", err, len(items))
	}
	return items[0]
}

func TestConservativeMovePolicyEnabledWhileTransferring(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	src := filepath.Join(srcDir, "changes.bin")
	dst := filepath.Join(dstDir, "changes.bin")
	want := writeRandomFile(t, src, 1024)
	task, item := createSingleItemTask(t, db, store.TaskMove, "sftp:source", "local", src, dst, store.ConflictResume)
	remote := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:source", kind: vfs.EndpointSFTP}
	local := vfs.NewLocalFS()
	conservative := false
	engine := NewEngine(db, func(id string) (EndpointInfo, error) {
		if id == "sftp:source" {
			return EndpointInfo{FS: remote, Site: store.Site{ConservativeMove: conservative}}, nil
		}
		return EndpointInfo{FS: local}, nil
	}, nil)
	engine.Faults = &FaultHooks{OnAfterTargetRenameBeforeCommit: func(store.TransferItem) error {
		conservative = true
		return nil
	}}
	result, err := engine.ExecuteItem(context.Background(), task, item)
	if err != nil || result.State != store.StateCompletedSourceRetain {
		t.Fatalf("move did not honor current policy: state=%s err=%v", result.State, err)
	}
	if got, err := os.ReadFile(src); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("original was not retained: %v", err)
	}
}

func TestWatermarkTrackerOutOfOrder(t *testing.T) {
	wt := NewWatermarkTracker(0)
	if got := wt.Ack(200, 300); got != 0 {
		t.Fatalf("expected committed=0 with hole [0,200), got %d", got)
	}
	if got := wt.Ack(100, 200); got != 0 {
		t.Fatalf("expected committed=0 with hole [0,100), got %d", got)
	}
	if got := wt.Ack(0, 100); got != 300 {
		t.Fatalf("expected committed=300 once hole filled, got %d", got)
	}
	if got := wt.Ack(400, 500); got != 300 {
		t.Fatalf("expected committed=300 with hole [300,400), got %d", got)
	}
	if got := wt.Ack(300, 400); got != 500 {
		t.Fatalf("expected committed=500, got %d", got)
	}
}

func TestConcurrentWriteHoleCrashAndResume(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	srcPath := filepath.Join(srcDir, "large.bin")
	dstPath := filepath.Join(dstDir, "large.bin")
	origData := writeRandomFile(t, srcPath, 512*1024) // 512KB -> 8 chunks of 64KB

	localFS := vfs.NewLocalFS()
	remoteFS := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:r1", kind: vfs.EndpointSFTP, remoteFullHash: true}

	resolver := func(id string) (EndpointInfo, error) {
		if id == "local" {
			return EndpointInfo{FS: localFS}, nil
		}
		return EndpointInfo{FS: remoteFS}, nil
	}

	task, item := createSingleItemTask(t, db, store.TaskCopy, "local", "sftp:r1", srcPath, dstPath, store.ConflictResume)

	// Run 1: inject crash mid-concurrent-write, then artificially append an out-of-order tail past committed_offset
	// to simulate concurrent chunk writes leaving a hole before crash.
	eng1 := NewEngine(db, resolver, nil)
	eng1.ChunkSize = 64 * 1024
	eng1.Workers = 4
	var writes atomic.Int32
	eng1.Faults = &FaultHooks{
		OnAfterChunkWrite: func(offset, length, committed int64) error {
			if writes.Add(1) >= 2 {
				return ErrInjectedCrash
			}
			return nil
		},
	}

	crashedItem, err := eng1.ExecuteItem(context.Background(), task, item)
	if !errors.Is(err, ErrInjectedCrash) {
		t.Fatalf("expected injected crash, got %v", err)
	}

	// Simulate an out-of-order late chunk written past committed_offset leaving a zero-hole in stage file!
	f, err := os.OpenFile(crashedItem.StagePath, os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("open stage file: %v", err)
	}
	if _, err := f.WriteAt([]byte("OUT_OF_ORDER_TAIL_CREATING_HOLE"), crashedItem.CommittedOffset+128*1024); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	// Run 2 (recovery): must truncate to persisted committed_offset, resume, verify full SHA-256, and commit.
	persisted := reloadItem(t, db, task.ID)
	eng2 := NewEngine(db, resolver, nil)
	eng2.ChunkSize = 64 * 1024
	eng2.Workers = 4
	doneItem, err := eng2.ExecuteItem(context.Background(), task, persisted)
	if err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	if doneItem.State != store.StateDone {
		t.Fatalf("expected done, got %s", doneItem.State)
	}

	gotData, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatalf("read committed target: %v", err)
	}
	if !bytes.Equal(gotData, origData) {
		t.Fatalf("resumed file content corrupted (sha mismatch: got %s want %s)", ComputeBytesSHA256(gotData), ComputeBytesSHA256(origData))
	}
}

func TestSftpOnlyFastCopyCommittingRecovery(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	srcPath := filepath.Join(srcDir, "fastcopy.bin")
	dstPath := filepath.Join(dstDir, "fastcopy.bin")
	origData := writeRandomFile(t, srcPath, 300*1024)

	localFS := vfs.NewLocalFS()
	sftpOnly := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:only", kind: vfs.EndpointSFTP, remoteFullHash: false}
	resolver := func(id string) (EndpointInfo, error) {
		if id == "local" {
			return EndpointInfo{FS: localFS}, nil
		}
		return EndpointInfo{FS: sftpOnly}, nil
	}

	task, item := createSingleItemTask(t, db, store.TaskCopy, "local", "sftp:only", srcPath, dstPath, store.ConflictOverwrite)

	// Crash AFTER target rename, BEFORE DB writes done!
	eng1 := NewEngine(db, resolver, nil)
	eng1.Faults = &FaultHooks{
		OnAfterTargetRenameBeforeCommit: func(it store.TransferItem) error {
			return ErrInjectedCrash
		},
	}
	_, err := eng1.ExecuteItem(context.Background(), task, item)
	if !errors.Is(err, ErrInjectedCrash) {
		t.Fatalf("expected injected crash, got %v", err)
	}

	persisted := reloadItem(t, db, task.ID)
	if persisted.State != store.StateCommitting {
		t.Fatalf("expected persisted state=committing, got %s", persisted.State)
	}
	if persisted.VerifyMode != store.VerifySampleSHA256 || persisted.ExpectedDigest == "" {
		t.Fatalf("expected persisted sample_sha256 & digest, got mode=%s digest=%q", persisted.VerifyMode, persisted.ExpectedDigest)
	}

	// Recovery must verify official target using persisted sample_sha256 without requiring source_full_hash.
	eng2 := NewEngine(db, resolver, nil)
	doneItem, err := eng2.ExecuteItem(context.Background(), task, persisted)
	if err != nil {
		t.Fatalf("committing recovery failed: %v", err)
	}
	if doneItem.State != store.StateDone {
		t.Fatalf("expected done, got %s", doneItem.State)
	}
	gotData, _ := os.ReadFile(dstPath)
	if !bytes.Equal(gotData, origData) {
		t.Fatalf("target data mismatch")
	}
}

func TestSftpOnlyMoveForcesFullReadbackVerification(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	srcPath := filepath.Join(srcDir, "move_sftp_only.bin")
	dstPath := filepath.Join(dstDir, "move_sftp_only.bin")
	origData := writeRandomFile(t, srcPath, 300*1024)

	localFS := vfs.NewLocalFS()
	sftpOnly := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:only", kind: vfs.EndpointSFTP, remoteFullHash: false}
	resolver := func(id string) (EndpointInfo, error) {
		if id == "local" {
			return EndpointInfo{FS: localFS}, nil
		}
		return EndpointInfo{FS: sftpOnly}, nil
	}

	task, item := createSingleItemTask(t, db, store.TaskMove, "local", "sftp:only", srcPath, dstPath, store.ConflictOverwrite)
	eng := NewEngine(db, resolver, nil)
	doneItem, err := eng.ExecuteItem(context.Background(), task, item)
	if err != nil {
		t.Fatalf("sftp-only move failed: %v", err)
	}
	if doneItem.State != store.StateDone {
		t.Fatalf("expected done, got %s", doneItem.State)
	}
	if doneItem.VerifyMode != store.VerifyFullSHA256 {
		t.Fatalf("move MUST force full_sha256, got %s", doneItem.VerifyMode)
	}
	if sftpOnly.fullHashCalls.Load() < 1 {
		t.Fatalf("expected SFTP-only move to run full sequential readback hash on target")
	}
	if _, err := os.Stat(srcPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected source removed after verified move")
	}
	gotData, _ := os.ReadFile(dstPath)
	if !bytes.Equal(gotData, origData) {
		t.Fatalf("target content mismatch")
	}
}

func TestBackupSwapMidCrashRecoveryAndPersistBeforeCleanup(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	srcPath := filepath.Join(srcDir, "overwrite.bin")
	dstPath := filepath.Join(dstDir, "overwrite.bin")
	newData := writeRandomFile(t, srcPath, 128*1024)
	oldData := writeRandomFile(t, dstPath, 64*1024)

	localFS := vfs.NewLocalFS()
	noPosixRenameFS := &mockFS{
		LocalFS:              vfs.NewLocalFS(),
		customID:             "sftp:noposix",
		kind:                 vfs.EndpointSFTP,
		remoteFullHash:       true,
		disableAtomicReplace: true,
	}
	resolver := func(id string) (EndpointInfo, error) {
		if id == "local" {
			return EndpointInfo{FS: localFS}, nil
		}
		return EndpointInfo{FS: noPosixRenameFS}, nil
	}

	task, item := createSingleItemTask(t, db, store.TaskCopy, "local", "sftp:noposix", srcPath, dstPath, store.ConflictOverwrite)

	// Crash right AFTER old target is moved to .tuu-bak.<id>, BEFORE stage is renamed to official dstPath!
	eng1 := NewEngine(db, resolver, nil)
	eng1.Faults = &FaultHooks{
		OnAfterBackupMoveBeforePublish: func(it store.TransferItem) error {
			return ErrInjectedCrash
		},
	}
	_, err := eng1.ExecuteItem(context.Background(), task, item)
	if !errors.Is(err, ErrInjectedCrash) {
		t.Fatalf("expected injected crash, got %v", err)
	}

	persisted := reloadItem(t, db, task.ID)
	if persisted.BackupPath == "" {
		t.Fatalf("expected backup_path persisted before moving old target")
	}
	if _, err := os.Stat(dstPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected official dstPath temporarily absent during mid-swap crash")
	}
	bakBytes, err := os.ReadFile(persisted.BackupPath)
	if err != nil || !bytes.Equal(bakBytes, oldData) {
		t.Fatalf("expected backup file to preserve old target data intact")
	}

	// Recovery must publish stage -> official dstPath, persist done, and then delete backup file.
	eng2 := NewEngine(db, resolver, nil)
	doneItem, err := eng2.ExecuteItem(context.Background(), task, persisted)
	if err != nil {
		t.Fatalf("backup-swap recovery failed: %v", err)
	}
	if doneItem.State != store.StateDone {
		t.Fatalf("expected done, got %s", doneItem.State)
	}
	gotData, _ := os.ReadFile(dstPath)
	if !bytes.Equal(gotData, newData) {
		t.Fatalf("published target mismatch")
	}
	if _, err := os.Stat(persisted.BackupPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected backup file cleaned up after done persisted")
	}
}

func TestMoveAllCrashWindowsAndTOCTOUProtection(t *testing.T) {
	t.Run("CrashAfterTargetRenameBeforeDBCommit", func(t *testing.T) {
		db, srcDir, dstDir := newTestEnv(t)
		srcPath := filepath.Join(srcDir, "m1.bin")
		dstPath := filepath.Join(dstDir, "m1.bin")
		origData := writeRandomFile(t, srcPath, 100*1024)

		fsA := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:a", kind: vfs.EndpointSFTP, remoteFullHash: true}
		fsB := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:b", kind: vfs.EndpointSFTP, remoteFullHash: true}
		resolver := func(id string) (EndpointInfo, error) {
			if id == "sftp:a" {
				return EndpointInfo{FS: fsA}, nil
			}
			return EndpointInfo{FS: fsB}, nil
		}

		task, item := createSingleItemTask(t, db, store.TaskMove, "sftp:a", "sftp:b", srcPath, dstPath, store.ConflictOverwrite)
		eng1 := NewEngine(db, resolver, nil)
		eng1.Faults = &FaultHooks{
			OnAfterTargetRenameBeforeCommit: func(it store.TransferItem) error { return ErrInjectedCrash },
		}
		if _, err := eng1.ExecuteItem(context.Background(), task, item); !errors.Is(err, ErrInjectedCrash) {
			t.Fatalf("expected crash, got %v", err)
		}

		persisted := reloadItem(t, db, task.ID)
		if persisted.State != store.StateCommitting {
			t.Fatalf("expected state=committing, got %s", persisted.State)
		}

		eng2 := NewEngine(db, resolver, nil)
		doneItem, err := eng2.ExecuteItem(context.Background(), task, persisted)
		if err != nil || doneItem.State != store.StateDone {
			t.Fatalf("recovery failed: state=%s err=%v", doneItem.State, err)
		}
		if _, err := os.Stat(srcPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected source deleted")
		}
		got, _ := os.ReadFile(dstPath)
		if !bytes.Equal(got, origData) {
			t.Fatalf("target mismatch")
		}
	})

	t.Run("CrashAfterQuarantineBeforeDBDeleting", func(t *testing.T) {
		db, srcDir, dstDir := newTestEnv(t)
		srcPath := filepath.Join(srcDir, "m2.bin")
		dstPath := filepath.Join(dstDir, "m2.bin")
		origData := writeRandomFile(t, srcPath, 100*1024)

		fsA := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:a", kind: vfs.EndpointSFTP, remoteFullHash: true}
		fsB := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:b", kind: vfs.EndpointSFTP, remoteFullHash: true}
		resolver := func(id string) (EndpointInfo, error) {
			if id == "sftp:a" {
				return EndpointInfo{FS: fsA}, nil
			}
			return EndpointInfo{FS: fsB}, nil
		}

		task, item := createSingleItemTask(t, db, store.TaskMove, "sftp:a", "sftp:b", srcPath, dstPath, store.ConflictOverwrite)
		eng1 := NewEngine(db, resolver, nil)
		eng1.Faults = &FaultHooks{
			OnAfterQuarantineBeforeDeleting: func(it store.TransferItem) error { return ErrInjectedCrash },
		}
		if _, err := eng1.ExecuteItem(context.Background(), task, item); !errors.Is(err, ErrInjectedCrash) {
			t.Fatalf("expected crash, got %v", err)
		}

		persisted := reloadItem(t, db, task.ID)
		if persisted.State != store.StateQuarantiningSource || persisted.QuarantinePath == "" {
			t.Fatalf("expected quarantining_source with quarantine_path persisted, got state=%s q=%q", persisted.State, persisted.QuarantinePath)
		}
		// Original path is gone, quarantine file MUST still exist!
		if _, err := os.Stat(srcPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected srcPath moved to quarantine")
		}
		if _, err := os.Stat(persisted.QuarantinePath); err != nil {
			t.Fatalf("expected quarantine file still present before crash recovery: %v", err)
		}

		// Recovery must inspect quarantinePath, run full SHA-256 verification, delete quarantinePath, and finish!
		fsA.fullHashCalls.Store(0)
		eng2 := NewEngine(db, resolver, nil)
		doneItem, err := eng2.ExecuteItem(context.Background(), task, persisted)
		if err != nil || doneItem.State != store.StateDone {
			t.Fatalf("quarantine crash recovery failed: state=%s err=%v", doneItem.State, err)
		}
		if fsA.fullHashCalls.Load() < 1 {
			t.Fatalf("expected full SHA-256 verification on quarantine file before deletion")
		}
		if _, err := os.Stat(persisted.QuarantinePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected quarantine file deleted after recovery")
		}
		got, _ := os.ReadFile(dstPath)
		if !bytes.Equal(got, origData) {
			t.Fatalf("target mismatch")
		}
	})

	t.Run("CrashAfterDeleteBeforeDBDone", func(t *testing.T) {
		db, srcDir, dstDir := newTestEnv(t)
		srcPath := filepath.Join(srcDir, "m3.bin")
		dstPath := filepath.Join(dstDir, "m3.bin")
		writeRandomFile(t, srcPath, 80*1024)

		fsA := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:a", kind: vfs.EndpointSFTP, remoteFullHash: true}
		fsB := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:b", kind: vfs.EndpointSFTP, remoteFullHash: true}
		resolver := func(id string) (EndpointInfo, error) {
			if id == "sftp:a" {
				return EndpointInfo{FS: fsA}, nil
			}
			return EndpointInfo{FS: fsB}, nil
		}

		task, item := createSingleItemTask(t, db, store.TaskMove, "sftp:a", "sftp:b", srcPath, dstPath, store.ConflictOverwrite)
		eng1 := NewEngine(db, resolver, nil)
		eng1.Faults = &FaultHooks{
			OnAfterDeleteBeforeDone: func(it store.TransferItem) error { return ErrInjectedCrash },
		}
		if _, err := eng1.ExecuteItem(context.Background(), task, item); !errors.Is(err, ErrInjectedCrash) {
			t.Fatalf("expected crash, got %v", err)
		}

		persisted := reloadItem(t, db, task.ID)
		if persisted.State != store.StateDeletingSource {
			t.Fatalf("expected state=deleting_source, got %s", persisted.State)
		}

		eng2 := NewEngine(db, resolver, nil)
		doneItem, err := eng2.ExecuteItem(context.Background(), task, persisted)
		if err != nil || doneItem.State != store.StateDone {
			t.Fatalf("recovery after delete failed: state=%s err=%v", doneItem.State, err)
		}
	})

	t.Run("TOCTOU_SourceReplacedAfterVerifyBeforeQuarantine", func(t *testing.T) {
		db, srcDir, dstDir := newTestEnv(t)
		srcPath := filepath.Join(srcDir, "race.bin")
		dstPath := filepath.Join(dstDir, "race.bin")
		origData := writeRandomFile(t, srcPath, 100*1024)
		newVersionData := make([]byte, 100*1024) // EXACT same size, completely different content!
		if _, err := rand.Read(newVersionData); err != nil {
			t.Fatal(err)
		}

		fsA := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:a", kind: vfs.EndpointSFTP, remoteFullHash: true}
		fsB := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:b", kind: vfs.EndpointSFTP, remoteFullHash: true}
		resolver := func(id string) (EndpointInfo, error) {
			if id == "sftp:a" {
				return EndpointInfo{FS: fsA}, nil
			}
			return EndpointInfo{FS: fsB}, nil
		}

		task, item := createSingleItemTask(t, db, store.TaskMove, "sftp:a", "sftp:b", srcPath, dstPath, store.ConflictOverwrite)
		eng := NewEngine(db, resolver, nil)
		eng.Faults = &FaultHooks{
			// External process replaces srcPath right after target commit & verify, right BEFORE quarantine rename!
			OnAfterVerifyBeforeQuarantine: func(it store.TransferItem) error {
				return os.WriteFile(srcPath, newVersionData, 0o644)
			},
		}

		res, err := eng.ExecuteItem(context.Background(), task, item)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.State != store.StateCompletedSourceChanged {
			t.Fatalf("expected completed_source_changed, got %s", res.State)
		}
		// Target must contain original moved data.
		gotDst, _ := os.ReadFile(dstPath)
		if !bytes.Equal(gotDst, origData) {
			t.Fatalf("target data mismatch")
		}
		// Source path MUST preserve the new file version (restored safely, NEVER deleted)!
		gotSrc, err := os.ReadFile(srcPath)
		if err != nil {
			t.Fatalf("new source version was wrongly deleted: %v", err)
		}
		if !bytes.Equal(gotSrc, newVersionData) {
			t.Fatalf("restored source does not match new file version")
		}
	})
}

func TestSameHostFastMoveGenericFailureFallbackAndPermError(t *testing.T) {
	t.Run("GenericFailure_FallsBackToTwoPhase", func(t *testing.T) {
		db, srcDir, dstDir := newTestEnv(t)
		srcPath := filepath.Join(srcDir, "xdev.bin")
		dstPath := filepath.Join(dstDir, "xdev.bin")
		origData := writeRandomFile(t, srcPath, 64*1024)

		// First pure rename returns ErrGenericFailure (simulating OpenSSH SFTP EXDEV -> SSH_FX_FAILURE);
		// subsequent stage/quarantine renames succeed normally!
		var firstRename atomic.Bool
		firstRename.Store(true)
		baseLocal := vfs.NewLocalFS()
		fs := &oneShotFailRenameFS{
			mockFS:    &mockFS{LocalFS: baseLocal, customID: "sftp:same", kind: vfs.EndpointSFTP, remoteFullHash: true},
			failFirst: &firstRename,
			firstErr:  vfs.ErrGenericFailure,
		}
		resolver := func(id string) (EndpointInfo, error) { return EndpointInfo{FS: fs}, nil }

		task, item := createSingleItemTask(t, db, store.TaskMove, "sftp:same", "sftp:same", srcPath, dstPath, store.ConflictOverwrite)
		eng := NewEngine(db, resolver, nil)
		res, err := eng.ExecuteItem(context.Background(), task, item)
		if err != nil || res.State != store.StateDone {
			t.Fatalf("expected generic-failure fallback to succeed via two-phase move, state=%s err=%v", res.State, err)
		}
		if _, err := os.Stat(srcPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected source deleted after two-phase fallback")
		}
		got, _ := os.ReadFile(dstPath)
		if !bytes.Equal(got, origData) {
			t.Fatalf("target mismatch")
		}
	})

	t.Run("PermissionDenied_DoesNotFallback", func(t *testing.T) {
		db, srcDir, dstDir := newTestEnv(t)
		srcPath := filepath.Join(srcDir, "perm.bin")
		dstPath := filepath.Join(dstDir, "perm.bin")
		writeRandomFile(t, srcPath, 16*1024)

		var firstRename atomic.Bool
		firstRename.Store(true)
		fs := &oneShotFailRenameFS{
			mockFS:    &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:same", kind: vfs.EndpointSFTP, remoteFullHash: true},
			failFirst: &firstRename,
			firstErr:  vfs.ErrPermission,
		}
		resolver := func(id string) (EndpointInfo, error) { return EndpointInfo{FS: fs}, nil }

		task, item := createSingleItemTask(t, db, store.TaskMove, "sftp:same", "sftp:same", srcPath, dstPath, store.ConflictOverwrite)
		eng := NewEngine(db, resolver, nil)
		res, err := eng.ExecuteItem(context.Background(), task, item)
		if err == nil || res.State != store.StateFailed {
			t.Fatalf("expected permission error to fail immediately without fallback, state=%s err=%v", res.State, err)
		}
		if _, err := os.Stat(dstPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("target should NOT have been created on permission error")
		}
	})
}

type oneShotFailRenameFS struct {
	*mockFS
	failFirst *atomic.Bool
	firstErr  error
}

func (o *oneShotFailRenameFS) RenameNoReplace(ctx context.Context, oldPath, newPath string) error {
	if o.failFirst.Swap(false) {
		return o.firstErr
	}
	return o.mockFS.RenameNoReplace(ctx, oldPath, newPath)
}

func TestMoveFileToSameDirectoryRejectedAndPreservesSource(t *testing.T) {
	db, srcDir, _ := newTestEnv(t)
	filePath := filepath.Join(srcDir, "important.bin")
	origData := writeRandomFile(t, filePath, 64*1024)

	localFS := vfs.NewLocalFS()
	resolver := func(id string) (EndpointInfo, error) {
		return EndpointInfo{FS: localFS}, nil
	}

	q := NewQueue(db, resolver, nil)
	// Attempting to move file into its own directory under default ConflictResume must be rejected!
	if _, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:           store.TaskMove,
		SrcEndpoint:    "local",
		DstEndpoint:    "local",
		SrcPath:        filePath,
		DstDir:         srcDir,
		ConflictPolicy: store.ConflictResume,
	}); !errors.Is(err, ErrSameSourceAndTarget) {
		t.Fatalf("expected ErrSameSourceAndTarget from Enqueue, got %v", err)
	}

	// Defense-in-depth: even direct Engine.ExecuteItem must refuse same-path move and keep source intact!
	task, item := createSingleItemTask(t, db, store.TaskMove, "local", "local", filePath, filePath, store.ConflictResume)
	res, err := NewEngine(db, resolver, nil).ExecuteItem(context.Background(), task, item)
	if !errors.Is(err, ErrSameSourceAndTarget) || res.State != store.StateFailed {
		t.Fatalf("expected Engine ErrSameSourceAndTarget, got state=%s err=%v", res.State, err)
	}

	got, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("source file was destroyed: %v", err)
	}
	if !bytes.Equal(got, origData) {
		t.Fatalf("source file content altered")
	}

	// Moving a directory into its own subdirectory must also be rejected!
	nestedDir := filepath.Join(srcDir, "parent", "child")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:           store.TaskMove,
		SrcEndpoint:    "local",
		DstEndpoint:    "local",
		SrcPath:        filepath.Join(srcDir, "parent"),
		DstDir:         nestedDir,
		ConflictPolicy: store.ConflictOverwrite,
	}); !errors.Is(err, ErrTargetInsideSource) {
		t.Fatalf("expected ErrTargetInsideSource, got %v", err)
	}
}

func TestSkipPolicyNeverOverwritesFileCreatedMidTransfer(t *testing.T) {
	for _, kind := range []store.TaskKind{store.TaskCopy, store.TaskMove} {
		t.Run(string(kind), func(t *testing.T) {
			db, srcDir, dstDir := newTestEnv(t)
			srcPath := filepath.Join(srcDir, "doc.txt")
			dstPath := filepath.Join(dstDir, "doc.txt")
			srcData := writeRandomFile(t, srcPath, 96*1024)
			concurrentDstData := []byte("CREATED_DURING_UPLOAD_MUST_NOT_BE_OVERWRITTEN")

			fsA := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:a", kind: vfs.EndpointSFTP, remoteFullHash: true}
			fsB := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:b", kind: vfs.EndpointSFTP, remoteFullHash: true}
			resolver := func(id string) (EndpointInfo, error) {
				if id == "sftp:a" {
					return EndpointInfo{FS: fsA}, nil
				}
				return EndpointInfo{FS: fsB}, nil
			}

			task, item := createSingleItemTask(t, db, kind, "sftp:a", "sftp:b", srcPath, dstPath, store.ConflictSkip)
			eng := NewEngine(db, resolver, nil)
			// Destination does NOT exist at enqueue/start, but appears right before publish!
			eng.Faults = &FaultHooks{
				OnBeforePublish: func(it store.TransferItem) error {
					return os.WriteFile(dstPath, concurrentDstData, 0o644)
				},
			}

			res, err := eng.ExecuteItem(context.Background(), task, item)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			// Destination file created mid-transfer MUST NOT be overwritten!
			gotDst, err := os.ReadFile(dstPath)
			if err != nil {
				t.Fatalf("read dst: %v", err)
			}
			if !bytes.Equal(gotDst, concurrentDstData) {
				t.Fatalf("skip policy overwrote concurrently created destination file!")
			}

			// Stage file must be cleaned up.
			if _, err := os.Stat(res.StagePath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected stage file cleaned up after skip")
			}

			if kind == store.TaskMove {
				if res.State != store.StateCompletedSourceRetain {
					t.Fatalf("expected skipped move state=completed_source_retained, got %s", res.State)
				}
				// Source file MUST NOT be deleted when move was skipped!
				gotSrc, err := os.ReadFile(srcPath)
				if err != nil || !bytes.Equal(gotSrc, srcData) {
					t.Fatalf("skipped move deleted or corrupted source file: err=%v", err)
				}
			} else if res.State != store.StateDone {
				t.Fatalf("expected skipped copy state=done, got %s", res.State)
			}
		})
	}
}

func TestCancelRunningTaskTransitionsToCanceledNotPaused(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	srcPath := filepath.Join(srcDir, "cancel_me.bin")
	writeRandomFile(t, srcPath, 512*1024)

	localFS := vfs.NewLocalFS()
	remoteFS := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:r1", kind: vfs.EndpointSFTP, remoteFullHash: true}
	resolver := func(id string) (EndpointInfo, error) {
		if id == "local" {
			return EndpointInfo{FS: localFS}, nil
		}
		return EndpointInfo{FS: remoteFS}, nil
	}

	var evMu sync.Mutex
	var events []ProgressEvent
	q := NewQueue(db, resolver, func(ev ProgressEvent) {
		evMu.Lock()
		events = append(events, ev)
		evMu.Unlock()
	})
	q.Engine().ChunkSize = 64 * 1024
	q.Engine().Workers = 1

	chunkStarted := make(chan struct{}, 1)
	allowContinue := make(chan struct{})
	q.Engine().Faults = &FaultHooks{
		OnAfterChunkWrite: func(offset, length, committed int64) error {
			select {
			case chunkStarted <- struct{}{}:
			default:
			}
			<-allowContinue
			return nil
		},
	}

	task, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:           store.TaskCopy,
		SrcEndpoint:    "local",
		DstEndpoint:    "sftp:r1",
		SrcPath:        srcPath,
		DstDir:         dstDir,
		ConflictPolicy: store.ConflictResume,
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	<-chunkStarted
	close(allowContinue)
	if err := q.CancelTask(task.ID); err != nil {
		t.Fatalf("cancel task: %v", err)
	}

	persistedTask, err := db.GetTask(task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if persistedTask.State != store.StateCanceled {
		t.Fatalf("expected DB task state=canceled, got %s", persistedTask.State)
	}

	items, err := db.ListItemsByTask(task.ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("list items: err=%v len=%d", err, len(items))
	}
	if items[0].State != store.StateCanceled {
		t.Fatalf("expected DB item state=canceled, got %s", items[0].State)
	}
	if items[0].StagePath != "" {
		if _, err := os.Stat(items[0].StagePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected stage file cleaned on cancel")
		}
	}

	evMu.Lock()
	var lastState store.ItemState
	if len(events) > 0 {
		lastState = events[len(events)-1].State
	}
	evMu.Unlock()
	if lastState != store.StateCanceled {
		t.Fatalf("expected final emitted event state=canceled, got %s", lastState)
	}

	// Resuming a canceled task MUST fail!
	if err := q.ResumeTask(task.ID); err == nil {
		t.Fatalf("expected ResumeTask to reject canceled task")
	}
}

func TestCopyAndMoveEmptyDirectoriesCreatedAtTarget(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)

	// 1. Completely empty root directory copy
	emptyDir := filepath.Join(srcDir, "empty_root")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 2. Tree containing nested empty subdirectories
	treeDir := filepath.Join(srcDir, "tree_with_empty")
	nestedEmpty := filepath.Join(treeDir, "a", "b_empty")
	if err := os.MkdirAll(nestedEmpty, 0o755); err != nil {
		t.Fatal(err)
	}

	localFS := vfs.NewLocalFS()
	remoteFS := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:r1", kind: vfs.EndpointSFTP, remoteFullHash: true}
	resolver := func(id string) (EndpointInfo, error) {
		if id == "local" {
			return EndpointInfo{FS: localFS}, nil
		}
		return EndpointInfo{FS: remoteFS}, nil
	}

	q := NewQueue(db, resolver, nil)

	t1, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:           store.TaskCopy,
		SrcEndpoint:    "local",
		DstEndpoint:    "sftp:r1",
		SrcPath:        emptyDir,
		DstDir:         dstDir,
		ConflictPolicy: store.ConflictResume,
	})
	if err != nil {
		t.Fatalf("enqueue empty dir copy: %v", err)
	}
	q.WaitTask(t1.ID)

	st1, err := os.Stat(filepath.Join(dstDir, "empty_root"))
	if err != nil || !st1.IsDir() {
		t.Fatalf("expected target empty_root directory created, err=%v", err)
	}

	// Move nested empty directory tree: target subdirs must be created AND source empty dirs removed.
	t2, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:           store.TaskMove,
		SrcEndpoint:    "local",
		DstEndpoint:    "sftp:r1",
		SrcPath:        treeDir,
		DstDir:         dstDir,
		ConflictPolicy: store.ConflictResume,
	})
	if err != nil {
		t.Fatalf("enqueue nested empty dir move: %v", err)
	}
	q.WaitTask(t2.ID)

	st2, err := os.Stat(filepath.Join(dstDir, "tree_with_empty", "a", "b_empty"))
	if err != nil || !st2.IsDir() {
		t.Fatalf("expected nested empty target dir created, err=%v", err)
	}
	if _, err := os.Stat(treeDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected empty source tree removed after move, err=%v", err)
	}
}

func TestMoveFileIntoSymlinkedAndHardlinkedSameFilePreservesSource(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	realDir := filepath.Join(srcDir, "real_dir")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origFile := filepath.Join(realDir, "unique.bin")
	origData := writeRandomFile(t, origFile, 64*1024)

	// Symlink alias pointing to the exact same directory!
	linkDir := filepath.Join(dstDir, "link_to_real_dir")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}

	localFS := vfs.NewLocalFS()
	resolver := func(id string) (EndpointInfo, error) {
		return EndpointInfo{FS: localFS}, nil
	}

	q := NewQueue(db, resolver, nil)
	// 1. Moving real_dir/unique.bin into link_to_real_dir/ MUST be rejected!
	if _, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:           store.TaskMove,
		SrcEndpoint:    "local",
		DstEndpoint:    "local",
		SrcPath:        origFile,
		DstDir:         linkDir,
		ConflictPolicy: store.ConflictResume,
	}); !errors.Is(err, ErrSameSourceAndTarget) {
		t.Fatalf("expected ErrSameSourceAndTarget when moving into symlink alias dir, got %v", err)
	}

	// 2. Defense-in-depth: direct Engine.ExecuteItem with symlinked dstPath must also refuse!
	symDstFile := filepath.Join(linkDir, "unique.bin")
	task, item := createSingleItemTask(t, db, store.TaskMove, "local", "local", origFile, symDstFile, store.ConflictResume)
	res, err := NewEngine(db, resolver, nil).ExecuteItem(context.Background(), task, item)
	if !errors.Is(err, ErrSameSourceAndTarget) || res.State != store.StateFailed {
		t.Fatalf("expected Engine to reject symlink-aliased same file, got state=%s err=%v", res.State, err)
	}

	// 3. Moving real_dir into link_to_real_dir/sub MUST be rejected as ErrTargetInsideSource!
	subDir := filepath.Join(realDir, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:           store.TaskMove,
		SrcEndpoint:    "local",
		DstEndpoint:    "local",
		SrcPath:        realDir,
		DstDir:         filepath.Join(linkDir, "sub"),
		ConflictPolicy: store.ConflictOverwrite,
	}); !errors.Is(err, ErrTargetInsideSource) {
		t.Fatalf("expected ErrTargetInsideSource via symlink alias, got %v", err)
	}

	// 4. Hard-linked alias in another directory MUST also be rejected as same file!
	otherDir := filepath.Join(dstDir, "other_dir")
	if err := os.MkdirAll(otherDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(origFile, filepath.Join(otherDir, "unique.bin")); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind:           store.TaskMove,
		SrcEndpoint:    "local",
		DstEndpoint:    "local",
		SrcPath:        origFile,
		DstDir:         otherDir,
		ConflictPolicy: store.ConflictResume,
	}); !errors.Is(err, ErrSameSourceAndTarget) {
		t.Fatalf("expected ErrSameSourceAndTarget for hard-linked same file, got %v", err)
	}

	// Original file MUST still exist and be 100% intact!
	got, err := os.ReadFile(origFile)
	if err != nil {
		t.Fatalf("unique file was lost: %v", err)
	}
	if !bytes.Equal(got, origData) {
		t.Fatalf("unique file content corrupted")
	}
}

func TestReconcileStaleTasksOnStartupAndReconnectResume(t *testing.T) {
	db, srcDir, dstDir := newTestEnv(t)
	srcPath := filepath.Join(srcDir, "restart.bin")
	dstPath := filepath.Join(dstDir, "restart.bin")
	origData := writeRandomFile(t, srcPath, 64*1024)

	localFS := vfs.NewLocalFS()
	remoteFS := &mockFS{LocalFS: vfs.NewLocalFS(), customID: "sftp:r1", kind: vfs.EndpointSFTP, remoteFullHash: true}
	resolver := func(id string) (EndpointInfo, error) {
		if id == "local" {
			return EndpointInfo{FS: localFS}, nil
		}
		return EndpointInfo{FS: remoteFS}, nil
	}

	// Persist a stale in-flight task (as if app crashed mid-transfer) with item in pending/transferring.
	task, item := createSingleItemTask(t, db, store.TaskCopy, "local", "sftp:r1", srcPath, dstPath, store.ConflictResume)
	task.State = store.StateTransferring
	if err := db.UpdateTask(task); err != nil {
		t.Fatal(err)
	}
	item.State = store.StateTransferring
	if err := db.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	// Fresh Queue after restart reconciles stale transferring -> paused while keeping item state intact!
	q := NewQueue(db, resolver, nil)
	if err := q.ReconcileStaleTasksOnStartup(); err != nil {
		t.Fatalf("reconcile startup: %v", err)
	}
	reconciledTask, _ := db.GetTask(task.ID)
	if reconciledTask.State != store.StatePaused {
		t.Fatalf("expected stale transferring task reconciled to paused on startup, got %s", reconciledTask.State)
	}
	reconciledItem := reloadItem(t, db, task.ID)
	if reconciledItem.State != store.StateTransferring {
		t.Fatalf("expected item state preserved for exact crash recovery, got %s", reconciledItem.State)
	}

	// Resume directly works and finishes cleanly.
	if err := q.ResumeTask(task.ID); err != nil {
		t.Fatalf("resume reconciled task: %v", err)
	}
	q.WaitTask(task.ID)

	doneTask, _ := db.GetTask(task.ID)
	if doneTask.State != store.StateDone {
		t.Fatalf("expected task done after direct resume, got %s (%s)", doneTask.State, doneTask.ErrorMsg)
	}
	got, _ := os.ReadFile(dstPath)
	if !bytes.Equal(got, origData) {
		t.Fatalf("resumed output mismatch")
	}

	// Verify reconnect scheduler resumes a task left suspended/in-flight for sftp:r1.
	src2 := filepath.Join(srcDir, "reconn.bin")
	dst2 := filepath.Join(dstDir, "reconn.bin")
	d2 := writeRandomFile(t, src2, 32*1024)
	t2, _ := createSingleItemTask(t, db, store.TaskCopy, "local", "sftp:r1", src2, dst2, store.ConflictResume)
	t2.State = store.StateTransferring
	_ = db.UpdateTask(t2)

	resumedCount := q.ResumeTasksForEndpoint("sftp:r1")
	if resumedCount != 1 {
		t.Fatalf("expected ResumeTasksForEndpoint to schedule 1 task, got %d", resumedCount)
	}
	q.WaitTask(t2.ID)
	got2, _ := os.ReadFile(dst2)
	if !bytes.Equal(got2, d2) {
		t.Fatalf("reconnect-resumed output mismatch")
	}
}

func TestFindAvailableNameFallbackDeduplicatesTimestamp(t *testing.T) {
	tmp := t.TempDir()
	fs := vfs.NewLocalFS()
	dst := filepath.Join(tmp, "file.txt")
	if err := os.WriteFile(dst, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < 10000; i++ {
		if err := os.WriteFile(fmt.Sprintf("%s (%d)", dst, i), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Occupy the bare timestamp fallback for both seconds the call can land in.
	now := time.Now().Unix()
	for _, stamp := range []int64{now, now + 1} {
		if err := os.WriteFile(fmt.Sprintf("%s.%d", dst, stamp), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e := &Engine{}
	got := e.findAvailableName(context.Background(), fs, dst)
	if _, err := fs.Stat(context.Background(), got); !errors.Is(err, vfs.ErrNotFound) {
		t.Fatalf("fallback name %q already exists (err %v)", got, err)
	}
}
