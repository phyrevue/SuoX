package edit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tuu-sftp/internal/core/vfs"
)

type chunkCountFS struct {
	vfs.FileSystem
	mu     sync.Mutex
	chunks int
}

type chunkCountWriter struct {
	vfs.WriteAtCloser
	fs *chunkCountFS
}

func (w *chunkCountWriter) WriteAt(p []byte, off int64) (int, error) {
	w.fs.mu.Lock()
	w.fs.chunks++
	w.fs.mu.Unlock()
	return w.WriteAtCloser.WriteAt(p, off)
}

func (f *chunkCountFS) OpenWriteAt(ctx context.Context, path string, perm os.FileMode) (vfs.WriteAtCloser, error) {
	w, err := f.FileSystem.OpenWriteAt(ctx, path, perm)
	if err != nil {
		return nil, err
	}
	return &chunkCountWriter{WriteAtCloser: w, fs: f}, nil
}

func TestSyncBackStreamsLargeEditsInChunks(t *testing.T) {
	tmp := t.TempDir()
	remotePath := filepath.Join(tmp, "big.conf")
	if err := os.WriteFile(remotePath, bytes.Repeat([]byte("a"), 1024), 0o600); err != nil {
		t.Fatal(err)
	}
	fs := &chunkCountFS{FileSystem: &remoteLikeFS{LocalFS: vfs.NewLocalFS()}}
	mgr := newTestManager(t, filepath.Join(tmp, "cache"), fs, nil)
	mgr.PollInterval = time.Hour

	info, err := mgr.OpenRemoteFile(context.Background(), "sftp:r1", remotePath, "")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	sess := mgr.sessions[info.ID]

	updated := bytes.Repeat([]byte("b"), 3*1024*1024)
	if err := os.WriteFile(info.LocalPath, updated, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(updated)
	if err := mgr.syncBack(context.Background(), sess, hex.EncodeToString(sum[:])); err != nil {
		t.Fatalf("syncBack: %v", err)
	}

	got, err := os.ReadFile(remotePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, updated) {
		t.Fatalf("remote content mismatch: %d bytes", len(got))
	}
	fs.mu.Lock()
	chunks := fs.chunks
	fs.mu.Unlock()
	if chunks < 2 {
		t.Fatalf("expected a chunked upload, got %d WriteAt calls", chunks)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tuu-") {
			t.Fatalf("residue left behind: %s", e.Name())
		}
	}
}

func TestSyncBackRejectsLocalFileChangedAfterHashPass(t *testing.T) {
	tmp := t.TempDir()
	remotePath := filepath.Join(tmp, "race.conf")
	if err := os.WriteFile(remotePath, []byte("initial"), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := newTestManager(t, filepath.Join(tmp, "cache"), &remoteLikeFS{LocalFS: vfs.NewLocalFS()}, nil)
	mgr.PollInterval = time.Hour
	info, err := mgr.OpenRemoteFile(context.Background(), "sftp:r1", remotePath, "")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	sess := mgr.sessions[info.ID]
	if err := os.WriteFile(info.LocalPath, []byte("edited"), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := sha256.Sum256([]byte("something else"))
	err = mgr.syncBack(context.Background(), sess, hex.EncodeToString(stale[:]))
	if err == nil || !strings.Contains(err.Error(), "local file changed") {
		t.Fatalf("expected mid-write rejection, got %v", err)
	}
	got, _ := os.ReadFile(remotePath)
	if string(got) != "initial" {
		t.Fatalf("remote modified despite hash mismatch: %q", got)
	}
}