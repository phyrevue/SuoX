package sshpool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func TestBatchHashPathAndLineParsing(t *testing.T) {
	if !isBatchableHashPath("/public3/home/user/my file '1'.dat") {
		t.Fatalf("expected normal path with spaces/quotes to be batchable")
	}
	for _, bad := range []string{"", "relative/path", "/a\nb", "/a\rb", `/a\b`, "/a\x00b"} {
		if isBatchableHashPath(bad) {
			t.Fatalf("path %q should not be batchable", bad)
		}
	}

	sum := sha256.Sum256([]byte("hello"))
	hexSum := hex.EncodeToString(sum[:])
	for _, sep := range []string{"  ", " *"} {
		d, p, ok := parseBatchHashLine(hexSum + sep + "/tmp/my file.dat")
		if !ok || d != hexSum || p != "/tmp/my file.dat" {
			t.Fatalf("parseBatchHashLine failed: ok=%v d=%q p=%q", ok, d, p)
		}
	}
	if _, _, ok := parseBatchHashLine("not-a-hash  /tmp/x"); ok {
		t.Fatalf("expected invalid hex line to be rejected")
	}
}

func TestRemoteHashBatcherReusesSingleShellAndHandlesFallback(t *testing.T) {
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum not available on test host")
	}

	dir := t.TempDir()
	files := make(map[string]string)
	names := []string{
		"wfc1.dat",
		"wfc 2 with spaces.dat",
		"file'quote$.txt",
		"中文文件.log",
		"wfc5.dat",
		"wfc6.dat",
	}
	for i, name := range names {
		p := filepath.Join(dir, name)
		data := []byte(fmt.Sprintf("payload-%d-%s", i, name))
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		files[p] = hex.EncodeToString(sum[:])
	}

	var shellStarts atomic.Int32
	var fallbackCalls atomic.Int32
	script, err := batchShellCommand("sha256sum")
	if err != nil {
		t.Fatal(err)
	}

	batcher := newRemoteHashBatcherWithFuncs(
		"sha256sum",
		func() (*hashShellConn, error) {
			shellStarts.Add(1)
			// Strip leading "/bin/sh -c '" and trailing "'" to pass directly to /bin/sh -c.
			inner := script[len("/bin/sh -c '") : len(script)-1]
			cmd := exec.Command("/bin/sh", "-c", inner)
			stdin, err := cmd.StdinPipe()
			if err != nil {
				return nil, err
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				_ = stdin.Close()
				return nil, err
			}
			if err := cmd.Start(); err != nil {
				_ = stdin.Close()
				return nil, err
			}
			var once sync.Once
			return &hashShellConn{
				stdin:  stdin,
				stdout: stdout,
				close: func() {
					once.Do(func() {
						_ = stdin.Close()
						_ = cmd.Process.Kill()
						_ = cmd.Wait()
					})
				},
			}, nil
		},
		func(ctx context.Context, path string) (string, error) {
			fallbackCalls.Add(1)
			data, err := os.ReadFile(path)
			if err != nil {
				return "", err
			}
			sum := sha256.Sum256(data)
			return hex.EncodeToString(sum[:]), nil
		},
	)
	defer batcher.Close()

	// Fan out concurrent Hash calls across all files and verify all match using 1 shell.
	var wg sync.WaitGroup
	errs := make(chan error, len(files))
	for p, want := range files {
		wg.Add(1)
		go func(path, expected string) {
			defer wg.Done()
			got, err := batcher.Hash(context.Background(), path)
			if err != nil {
				errs <- fmt.Errorf("hash %s: %w", path, err)
				return
			}
			if got != expected {
				errs <- fmt.Errorf("hash %s = %s, want %s", path, got, expected)
			}
		}(p, want)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	if got := shellStarts.Load(); got != 1 {
		t.Fatalf("expected exactly 1 persistent hash shell start, got %d", got)
	}
	if got := fallbackCalls.Load(); got != 0 {
		t.Fatalf("expected 0 fallback calls for normal batchable paths, got %d", got)
	}

	// Missing file should fall back cleanly and surface an error without killing the shell.
	missingPath := filepath.Join(dir, "does-not-exist.dat")
	if _, err := batcher.Hash(context.Background(), missingPath); err == nil {
		t.Fatalf("expected error for missing file")
	}
	if fallbackCalls.Load() != 1 {
		t.Fatalf("expected 1 fallback call for missing path, got %d", fallbackCalls.Load())
	}

	// Subsequent valid file still reuses the exact same persistent shell.
	for p, want := range files {
		got, err := batcher.Hash(context.Background(), p)
		if err != nil || got != want {
			t.Fatalf("post-missing hash %s: got=%q err=%v want=%q", p, got, err, want)
		}
		break
	}
	if got := shellStarts.Load(); got != 1 {
		t.Fatalf("persistent shell should survive missing file without restarting, starts=%d", got)
	}

	// Non-batchable path (contains backslash) routes directly to fallback.
	if _, err := batcher.Hash(context.Background(), `/tmp/nonexistent\slash`); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected fallback ErrNotExist for backslash path, got %v", err)
	}
}

func TestRemoteHashBatcherCloseSkipsFallback(t *testing.T) {
	var fallbackCalls atomic.Int32
	started := make(chan struct{})
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = inR.Close()
		_ = inW.Close()
		_ = pr.Close()
		_ = pw.Close()
	}()

	batcher := newRemoteHashBatcherWithFuncs(
		"sha256sum",
		func() (*hashShellConn, error) {
			close(started)
			return &hashShellConn{
				stdin:  inW,
				stdout: pr,
				close: func() {
					_ = pw.Close()
					_ = inW.Close()
				},
			}, nil
		},
		func(ctx context.Context, path string) (string, error) {
			fallbackCalls.Add(1)
			return "unexpected", nil
		},
	)

	errCh := make(chan error, 1)
	go func() {
		_, herr := batcher.Hash(context.Background(), "/tmp/some-file.dat")
		errCh <- herr
	}()

	<-started
	batcher.Close()
	if herr := <-errCh; herr == nil {
		t.Fatalf("expected error after Close")
	}
	if got := fallbackCalls.Load(); got != 0 {
		t.Fatalf("expected 0 fallback calls after Close, got %d", got)
	}
}
