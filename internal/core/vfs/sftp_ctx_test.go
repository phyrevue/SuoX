package vfs

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

// stallConn simulates a black-holed connection: writes pass through but reads
// block once stalled, so SFTP responses never arrive. Close unblocks the read
// with EOF, mirroring how a real TCP close unblocks the recv loop.
type stallConn struct {
	net.Conn
	stalled atomic.Bool
	closed  chan struct{}
	once    sync.Once
}

func (c *stallConn) Read(p []byte) (int, error) {
	if c.stalled.Load() {
		<-c.closed
		return 0, io.EOF
	}
	return c.Conn.Read(p)
}

func (c *stallConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func newStallableSftpFS(t *testing.T) (*SftpFS, *stallConn) {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	sc := &stallConn{Conn: clientConn, closed: make(chan struct{})}
	srv, err := sftp.NewServer(serverConn, sftp.WithServerWorkingDirectory(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve() }()
	cli, err := sftp.NewClientPipe(sc, sc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cli.Close()
		_ = srv.Close()
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	return NewSftpFS("stall-test", cli, nil), sc
}

func TestReadUnblocksOnCancelDespiteDeadConnection(t *testing.T) {
	fs, sc := newStallableSftpFS(t)
	f, err := fs.client.Create("file.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	ctx, cancel := context.WithCancel(context.Background())
	rc, err := fs.OpenRead(ctx, "file.bin", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()

	sc.stalled.Store(true)
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err = rc.Read(make([]byte, 4096))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("read must return context.Canceled, got %v", err)
	}
	// 2s escalation grace + margin; must be far below any TCP timeout.
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("read took %v to unblock", elapsed)
	}
}

func TestWriteAtUnblocksOnCancelDespiteDeadConnection(t *testing.T) {
	fs, sc := newStallableSftpFS(t)
	ctx, cancel := context.WithCancel(context.Background())
	wc, err := fs.OpenWriteAt(ctx, "out.bin", 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer wc.Close()

	sc.stalled.Store(true)
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err = wc.WriteAt(make([]byte, 4096), 0)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("writeAt must return context.Canceled, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("writeAt took %v to unblock", elapsed)
	}
}

func TestListUnblocksOnTimeoutDespiteDeadConnection(t *testing.T) {
	fs, sc := newStallableSftpFS(t)
	sc.stalled.Store(true)

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := fs.List(ctx, ".")
	if !errors.Is(err, ErrConnectionTimeout) {
		t.Fatalf("List on black-holed connection must return ErrConnectionTimeout, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("List took %v to unblock", elapsed)
	}
}

func TestCheckAliveFailsFastOnDeadConnection(t *testing.T) {
	fs, sc := newStallableSftpFS(t)
	if err := fs.CheckAlive(context.Background()); err != nil {
		t.Fatalf("CheckAlive on healthy connection failed: %v", err)
	}
	sc.stalled.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := fs.CheckAlive(ctx); !errors.Is(err, ErrConnectionTimeout) {
		t.Fatalf("CheckAlive on stalled connection must return ErrConnectionTimeout, got %v", err)
	}
}

var _ io.ReadCloser = (*ctxFile)(nil)
var _ WriteAtCloser = (*ctxFile)(nil)

func TestCtxFileAwaitBoundedOnHungOp(t *testing.T) {
	orig := ctxFileGraceTimeout
	ctxFileGraceTimeout = 20 * time.Millisecond
	t.Cleanup(func() { ctxFileGraceTimeout = orig })

	ctx, cancel := context.WithCancel(context.Background())
	var aborted atomic.Bool
	unblock := make(chan struct{})
	defer close(unblock)

	cf := &ctxFile{
		ctx: ctx,
		abort: func() {
			aborted.Store(true)
		},
	}
	cancel()

	start := time.Now()
	_, err := cf.await(func() (int, error) {
		<-unblock
		return 0, io.EOF
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if !aborted.Load() {
		t.Fatal("expected abort callback to run after grace window")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("expected bounded return, took %v", elapsed)
	}
}
