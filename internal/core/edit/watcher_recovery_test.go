package edit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tuu-sftp/internal/core/transfer"
	"tuu-sftp/internal/core/vfs"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newTestManager(t *testing.T, cacheDir string, fs vfs.FileSystem, events chan EditEvent) *Manager {
	t.Helper()
	mgr := NewManager(cacheDir, func(string) (transfer.EndpointInfo, error) {
		return transfer.EndpointInfo{FS: fs}, nil
	}, func(ev EditEvent) {
		if events == nil {
			return
		}
		select {
		case events <- ev:
		default:
		}
	})
	mgr.LaunchFunc = nil
	t.Cleanup(mgr.CloseAll)
	return mgr
}

func TestConcurrentOpenCreatesSingleSession(t *testing.T) {
	tmp := t.TempDir()
	remotePath := filepath.Join(tmp, "remote.conf")
	writeTestFile(t, remotePath, "initial")
	mgr := newTestManager(t, filepath.Join(tmp, "cache"), &remoteLikeFS{LocalFS: vfs.NewLocalFS()}, nil)
	mgr.PollInterval = time.Hour

	const workers = 8
	ids := make([]string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			info, err := mgr.OpenRemoteFile(context.Background(), "sftp:r1", remotePath, "")
			if err != nil {
				t.Errorf("open: %v", err)
				return
			}
			ids[i] = info.ID
		}(i)
	}
	wg.Wait()

	sessions := mgr.ListSessions()
	if len(sessions) != 1 {
		t.Fatalf("expected 1 watch session, got %d", len(sessions))
	}
	for _, id := range ids {
		if id != sessions[0].ID {
			t.Fatalf("open returned session %q, want %q", id, sessions[0].ID)
		}
	}
}

type countingHashFS struct {
	vfs.FileSystem
	mu    sync.Mutex
	calls int
}

func (f *countingHashFS) FullHash(ctx context.Context, p string) (string, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	return f.FileSystem.FullHash(ctx, p)
}

func (f *countingHashFS) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func TestFailedUploadBacksOffInsteadOfHammeringRemote(t *testing.T) {
	tmp := t.TempDir()
	remotePath := filepath.Join(tmp, "remote.txt")
	writeTestFile(t, remotePath, "initial")
	fs := &countingHashFS{FileSystem: &remoteLikeFS{LocalFS: vfs.NewLocalFS()}}
	events := make(chan EditEvent, 64)
	mgr := newTestManager(t, filepath.Join(tmp, "cache"), fs, events)
	mgr.PollInterval = 25 * time.Millisecond

	sess, err := mgr.OpenRemoteFile(context.Background(), "sftp:r1", remotePath, "")
	if err != nil {
		t.Fatal(err)
	}
	// Permanent conflict: every upload attempt fails and must back off.
	writeTestFile(t, remotePath, "someone else's version")
	writeTestFile(t, sess.LocalPath, "local edits")

	deadline := time.After(300 * time.Millisecond)
	<-deadline
	// Without backoff this window holds ~12 attempts; exponential backoff allows ~4.
	if got := fs.count(); got > 8 {
		t.Fatalf("upload retried %d times in 300ms, expected backed-off retries", got)
	}
	if fs.count() < 2 {
		t.Fatalf("expected at least one retry, got %d attempts", fs.count())
	}
}

type stageCleanupFS struct {
	vfs.FileSystem
	onWrite func()

	mu            sync.Mutex
	cleanupCalled bool
	cleanupCtxErr error
}

func (f *stageCleanupFS) OpenWriteAt(ctx context.Context, p string, perm os.FileMode) (vfs.WriteAtCloser, error) {
	w, err := f.FileSystem.OpenWriteAt(ctx, p, perm)
	if err != nil {
		return nil, err
	}
	return &stageCleanupWriter{WriteAtCloser: w, onWrite: f.onWrite}, nil
}

func (f *stageCleanupFS) Remove(ctx context.Context, p string, recursive bool) error {
	if strings.Contains(p, ".tuu-edit.") {
		f.mu.Lock()
		f.cleanupCalled = true
		f.cleanupCtxErr = ctx.Err()
		f.mu.Unlock()
	}
	return f.FileSystem.Remove(ctx, p, recursive)
}

func (f *stageCleanupFS) cleanup() (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cleanupCalled, f.cleanupCtxErr
}

type stageCleanupWriter struct {
	vfs.WriteAtCloser
	onWrite func()
}

func (w *stageCleanupWriter) WriteAt(p []byte, off int64) (int, error) {
	if w.onWrite != nil {
		w.onWrite()
	}
	return w.WriteAtCloser.WriteAt(p, off)
}

func TestStoppedUploadStillCleansRemoteStage(t *testing.T) {
	tmp := t.TempDir()
	remoteDir := filepath.Join(tmp, "remote")
	if err := os.MkdirAll(remoteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	remotePath := filepath.Join(remoteDir, "file.txt")
	writeTestFile(t, remotePath, "initial")

	fs := &stageCleanupFS{FileSystem: &remoteLikeFS{LocalFS: vfs.NewLocalFS()}}
	mgr := newTestManager(t, filepath.Join(tmp, "cache"), fs, nil)
	mgr.PollInterval = 15 * time.Millisecond

	sess, err := mgr.OpenRemoteFile(context.Background(), "sftp:r1", remotePath, "")
	if err != nil {
		t.Fatal(err)
	}
	// Stopping the session mid-upload cancels the upload context.
	fs.onWrite = func() { mgr.StopSession(sess.ID) }
	writeTestFile(t, sess.LocalPath, "local edits")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if called, ctxErr := fs.cleanup(); called {
			if ctxErr != nil {
				t.Fatalf("stage cleanup ran with a canceled context: %v", ctxErr)
			}
			entries, err := os.ReadDir(remoteDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if strings.Contains(e.Name(), ".tuu-edit.") {
					t.Fatalf("stage file left behind: %s", e.Name())
				}
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("interrupted upload never cleaned its remote stage file")
}

func writeJournal(t *testing.T, dir string, j editJournal) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, editJournalName), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverCrashedEditRestoresReservedRemoteFile(t *testing.T) {
	tmp := t.TempDir()
	remoteDir := filepath.Join(tmp, "remote")
	if err := os.MkdirAll(remoteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	remotePath := filepath.Join(remoteDir, "nginx.conf")
	backupPath := remotePath + ".tuu-bak.crashed"
	stagePath := remotePath + ".tuu-edit.crashed"
	writeTestFile(t, backupPath, "original remote version")
	writeTestFile(t, stagePath, "half-uploaded edit")

	cacheDir := filepath.Join(tmp, "cache")
	sessionDir := filepath.Join(cacheDir, "abcd1234")
	localPath := filepath.Join(sessionDir, "nginx.conf")
	writeJournal(t, sessionDir, editJournal{
		EndpointID: "sftp:r1",
		RemotePath: remotePath,
		LocalPath:  localPath,
		StagePath:  stagePath,
		BackupPath: backupPath,
	})
	writeTestFile(t, localPath, "unsynced local edits")

	mgr := newTestManager(t, cacheDir, &remoteLikeFS{LocalFS: vfs.NewLocalFS()}, nil)
	reports := mgr.RecoverCrashedEdits(context.Background(), "sftp:r1")
	if len(reports) == 0 {
		t.Fatal("expected a recovery report")
	}
	if got, err := os.ReadFile(remotePath); err != nil || string(got) != "original remote version" {
		t.Fatalf("remote file not restored: %q, %v", got, err)
	}
	if _, err := os.Stat(stagePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale stage file survived recovery: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sessionDir, editJournalName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal not cleared after recovery: %v", err)
	}
	if got, err := os.ReadFile(localPath); err != nil || string(got) != "unsynced local edits" {
		t.Fatalf("local working copy lost: %q, %v", got, err)
	}
}

func TestRecoverCrashedEditKeepsPublishedFileAndBackup(t *testing.T) {
	tmp := t.TempDir()
	remotePath := filepath.Join(tmp, "file.txt")
	backupPath := remotePath + ".tuu-bak.crashed"
	writeTestFile(t, remotePath, "published edit")
	writeTestFile(t, backupPath, "previous version")

	cacheDir := filepath.Join(tmp, "cache")
	sessionDir := filepath.Join(cacheDir, "abcd1234")
	writeJournal(t, sessionDir, editJournal{
		EndpointID: "sftp:r1",
		RemotePath: remotePath,
		LocalPath:  filepath.Join(sessionDir, "file.txt"),
		BackupPath: backupPath,
	})

	mgr := newTestManager(t, cacheDir, &remoteLikeFS{LocalFS: vfs.NewLocalFS()}, nil)
	mgr.RecoverCrashedEdits(context.Background(), "sftp:r1")

	if got, err := os.ReadFile(remotePath); err != nil || string(got) != "published edit" {
		t.Fatalf("published file overwritten: %q, %v", got, err)
	}
	if got, err := os.ReadFile(backupPath); err != nil || string(got) != "previous version" {
		t.Fatalf("backup deleted without review: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(sessionDir, editJournalName)); err != nil {
		t.Fatalf("journal dropped while residue still needs review: %v", err)
	}
}

func TestRecoverCrashedEditSkipsOtherEndpoints(t *testing.T) {
	tmp := t.TempDir()
	remotePath := filepath.Join(tmp, "file.txt")
	backupPath := remotePath + ".tuu-bak.crashed"
	writeTestFile(t, backupPath, "original")

	cacheDir := filepath.Join(tmp, "cache")
	sessionDir := filepath.Join(cacheDir, "abcd1234")
	writeJournal(t, sessionDir, editJournal{
		EndpointID: "sftp:other",
		RemotePath: remotePath,
		BackupPath: backupPath,
	})

	mgr := newTestManager(t, cacheDir, &remoteLikeFS{LocalFS: vfs.NewLocalFS()}, nil)
	if reports := mgr.RecoverCrashedEdits(context.Background(), "sftp:r1"); len(reports) != 0 {
		t.Fatalf("recovered another endpoint's journal: %v", reports)
	}
	if _, err := os.Stat(remotePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("remote file touched for a different endpoint: %v", err)
	}
}
