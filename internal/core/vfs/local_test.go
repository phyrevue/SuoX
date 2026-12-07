package vfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func TestRenameNoReplaceRefusesExistingFile(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src.txt")
	dst := filepath.Join(tmp, "dst.txt")
	if err := os.WriteFile(src, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewLocalFS()
	if err := l.RenameNoReplace(context.Background(), src, dst); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("expected ErrAlreadyExists, got %v", err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "existing" {
		t.Fatalf("existing target overwritten: %q", got)
	}
}

func TestRenameNoReplaceMovesDirectory(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "srcdir")
	dst := filepath.Join(tmp, "dstdir")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "inner.txt"), []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewLocalFS()
	if err := l.RenameNoReplace(context.Background(), src, dst); err != nil {
		t.Fatalf("rename directory: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dst, "inner.txt")); err != nil || string(got) != "payload" {
		t.Fatalf("directory contents lost: %q, %v", got, err)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source directory still present: %v", err)
	}
}

func TestRenameNoReplaceRefusesExistingDirectory(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "srcdir")
	dst := filepath.Join(tmp, "dstdir")
	for _, d := range []string{src, dst} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dst, "keep.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewLocalFS()
	if err := l.RenameNoReplace(context.Background(), src, dst); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("expected ErrAlreadyExists, got %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dst, "keep.txt")); string(got) != "keep" {
		t.Fatalf("existing directory replaced: %q", got)
	}
}

// TestRenameNoReplaceConcurrentDirectoryCreators proves the check-and-rename is
// atomic: exactly one racer may publish the target directory.
func TestRenameNoReplaceConcurrentDirectoryCreators(t *testing.T) {
	tmp := t.TempDir()
	dst := filepath.Join(tmp, "target")
	l := NewLocalFS()

	const racers = 8
	srcs := make([]string, racers)
	for i := range srcs {
		srcs[i] = filepath.Join(tmp, "src"+string(rune('a'+i)))
		if err := os.MkdirAll(srcs[i], 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcs[i], "marker"), []byte{byte('a' + i)}, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var wins, exists atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			err := l.RenameNoReplace(context.Background(), srcs[i], dst)
			switch {
			case err == nil:
				wins.Add(1)
			case errors.Is(err, ErrAlreadyExists):
				exists.Add(1)
			default:
				t.Errorf("racer %d: unexpected error %v", i, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if wins.Load() != 1 {
		t.Fatalf("target published %d times, want exactly 1", wins.Load())
	}
	if exists.Load() != racers-1 {
		t.Fatalf("only %d racers saw ErrAlreadyExists, want %d", exists.Load(), racers-1)
	}
}
