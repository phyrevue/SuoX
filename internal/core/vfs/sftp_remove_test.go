package vfs

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pkg/sftp"
)

func newTempSftpFS(t *testing.T) (*SftpFS, string) {
	t.Helper()
	root := t.TempDir()
	clientConn, serverConn := net.Pipe()
	srv, err := sftp.NewServer(serverConn)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve() }()
	cli, err := sftp.NewClientPipe(clientConn, clientConn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cli.Close()
		_ = srv.Close()
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	return NewSftpFS("remove-test", cli, nil), root
}

func TestSftpRemoveUsesRemoteRemoveFastPathForDirectories(t *testing.T) {
	fs, root := newTempSftpFS(t)
	ctx := context.Background()

	var remoteCalls atomic.Int32
	fs.SetRemoteRemoveFunc(func(_ context.Context, remotePath string) error {
		remoteCalls.Add(1)
		return os.RemoveAll(remotePath)
	})

	// 1. Directory deletion uses remoteRemove once.
	dir := filepath.Join(root, "tmp")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if err := os.WriteFile(filepath.Join(dir, "sub", fmt.Sprintf("wfc-%02d.dat", i)), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := fs.Remove(ctx, dir, true); err != nil {
		t.Fatalf("Remove dir failed: %v", err)
	}
	if remoteCalls.Load() != 1 {
		t.Fatalf("remoteRemove calls = %d, want 1", remoteCalls.Load())
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory should be deleted: %v", err)
	}

	// 2. Single file and symlink to a directory must NOT call remoteRemove and must NOT follow the symlink.
	externalDir := filepath.Join(root, "important")
	if err := os.MkdirAll(externalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	externalFile := filepath.Join(externalDir, "keep.txt")
	if err := os.WriteFile(externalFile, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	sym := filepath.Join(root, "link-to-important")
	if err := os.Symlink(externalDir, sym); err != nil {
		t.Fatal(err)
	}
	plainFile := filepath.Join(root, "single.txt")
	if err := os.WriteFile(plainFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := fs.Remove(ctx, sym, true); err != nil {
		t.Fatalf("Remove symlink failed: %v", err)
	}
	if err := fs.Remove(ctx, plainFile, true); err != nil {
		t.Fatalf("Remove file failed: %v", err)
	}
	if remoteCalls.Load() != 1 {
		t.Fatalf("remoteRemove should not be invoked for symlink or file, got %d calls", remoteCalls.Load())
	}
	if _, err := os.Stat(externalFile); err != nil {
		t.Fatalf("symlink target must remain intact: %v", err)
	}

	// 3. Fallback to SFTP recursive deletion when remoteRemove fails.
	fallbackDir := filepath.Join(root, "fallback-dir")
	if err := os.MkdirAll(filepath.Join(fallbackDir, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fallbackDir, "nested", "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	fs.SetRemoteRemoveFunc(func(_ context.Context, _ string) error {
		return errors.New("restricted shell")
	})
	if err := fs.Remove(ctx, fallbackDir, true); err != nil {
		t.Fatalf("fallback Remove failed: %v", err)
	}
	if _, err := os.Stat(fallbackDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fallback dir should be deleted: %v", err)
	}

	// 4. Missing top-level path still returns ErrNotFound.
	if err := fs.Remove(ctx, filepath.Join(root, "does-not-exist"), true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing path, got %v", err)
	}
}

func TestSftpRemoveRecursiveConcurrentAndRaceTolerant(t *testing.T) {
	fs, root := newTempSftpFS(t)
	ctx := context.Background()

	// Create an external dir referenced by a symlink inside the deleted tree.
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "precious.dat")
	if err := os.WriteFile(outsideFile, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(root, "qe-tmp")
	if err := os.MkdirAll(filepath.Join(dir, "save", "k001"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "ext-link")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		sub := dir
		if i%2 == 0 {
			sub = filepath.Join(dir, "save", "k001")
		}
		if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("f-%02d.wfc", i)), []byte("wavefn"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Simulate two concurrent recursive deletes racing on the same directory.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = fs.Remove(ctx, dir, true)
		}(i)
	}
	wg.Wait()

	// At least one must succeed, and the other may only succeed or observe ErrNotFound at top-level Lstat.
	for i, err := range errs {
		if err != nil && !errors.Is(err, ErrNotFound) {
			t.Fatalf("concurrent Remove #%d failed unexpectedly: %v", i, err)
		}
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory should be completely removed: %v", err)
	}
	if _, err := os.Stat(outsideFile); err != nil {
		t.Fatalf("symlink target outside directory must not be touched: %v", err)
	}
}
