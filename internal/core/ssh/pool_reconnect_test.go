package sshpool

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"suox/internal/core/store"
	"suox/internal/core/vfs"
)

func TestIsConnectionLostError(t *testing.T) {
	positives := []error{
		io.EOF,
		io.ErrUnexpectedEOF,
		net.ErrClosed,
		vfs.ErrConnectionTimeout,
		sftp.ErrSSHFxConnectionLost,
		sftp.ErrSSHFxNoConnection,
		syscall.EPIPE,
		syscall.ECONNRESET,
		errors.New("sftp: connection lost during read"),
		errors.New("write tcp: broken pipe"),
		errors.New("ssh: disconnect, reason 11"),
	}
	for _, err := range positives {
		if !IsConnectionLostError(err) {
			t.Fatalf("expected IsConnectionLostError(%v) = true", err)
		}
	}

	negatives := []error{
		nil,
		context.Canceled,
		vfs.ErrNotFound,
		vfs.ErrPermission,
		vfs.ErrAlreadyExists,
		vfs.ErrUnsupported,
		errors.New("no such file"),
	}
	for _, err := range negatives {
		if IsConnectionLostError(err) {
			t.Fatalf("expected IsConnectionLostError(%v) = false", err)
		}
	}
}

type miniSFTPServer struct {
	addr     string
	port     int
	hostKey  ssh.PublicKey
	listener net.Listener
	dials    atomic.Int32
	mu       sync.Mutex
	conns    []net.Conn
}

func startMiniSFTPServer(t *testing.T, clientPub ssh.PublicKey) *miniSFTPServer {
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}

	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(c ssh.ConnMetadata, pub ssh.PublicKey) (*ssh.Permissions, error) {
			if string(pub.Marshal()) == string(clientPub.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("unauthorized key")
		},
	}
	cfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &miniSFTPServer{
		addr:     ln.Addr().String(),
		port:     ln.Addr().(*net.TCPAddr).Port,
		hostKey:  hostSigner.PublicKey(),
		listener: ln,
	}
	t.Cleanup(func() {
		_ = ln.Close()
		srv.DropAllConnections()
	})

	go func() {
		for {
			rawConn, err := ln.Accept()
			if err != nil {
				return
			}
			srv.dials.Add(1)
			srv.mu.Lock()
			srv.conns = append(srv.conns, rawConn)
			srv.mu.Unlock()
			go func(nc net.Conn) {
				defer nc.Close()
				sconn, chans, reqs, err := ssh.NewServerConn(nc, cfg)
				if err != nil {
					return
				}
				defer sconn.Close()
				go ssh.DiscardRequests(reqs)
				for newChan := range chans {
					if newChan.ChannelType() != "session" {
						_ = newChan.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					ch, chReqs, err := newChan.Accept()
					if err != nil {
						continue
					}
					go func(channel ssh.Channel, in <-chan *ssh.Request) {
						defer channel.Close()
						for req := range in {
							switch req.Type {
							case "subsystem":
								if len(req.Payload) >= 4 && string(req.Payload[4:]) == "sftp" {
									_ = req.Reply(true, nil)
									server, err := sftp.NewServer(channel)
									if err == nil {
										_ = server.Serve()
										_ = server.Close()
									}
									return
								}
								_ = req.Reply(false, nil)
							default:
								if req.WantReply {
									_ = req.Reply(false, nil)
								}
							}
						}
					}(ch, chReqs)
				}
			}(rawConn)
		}
	}()
	return srv
}

func (s *miniSFTPServer) DropAllConnections() {
	s.mu.Lock()
	conns := s.conns
	s.conns = nil
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func TestPoolReconnectRecoversDroppedAndStaleSessions(t *testing.T) {
	tmp := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(tmp, "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(keyPEM), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := startMiniSFTPServer(t, clientPub)
	khPath := filepath.Join(tmp, "known_hosts")
	kh := NewKnownHostsManager(khPath)
	hostLine := fmt.Sprintf("[127.0.0.1]:%d %s", srv.port, stringsTrimmedKey(srv.hostKey))
	if err := os.WriteFile(khPath, []byte(hostLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	pool := NewPool(nil, kh)
	defer pool.CloseAll()

	var disconnects atomic.Int32
	pool.SetOnDisconnect(func(string) { disconnects.Add(1) })

	site := store.Site{
		ID:       "site-1",
		Name:     "Test SFTP",
		Host:     "127.0.0.1",
		Port:     srv.port,
		Username: "tester",
		AuthType: store.AuthKey,
		KeyPath:  keyPath,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. Initial connect works.
	sess1, err := pool.Connect(ctx, site, "")
	if err != nil {
		t.Fatalf("initial connect: %v", err)
	}
	if _, err := sess1.FS.List(ctx, tmp); err != nil {
		t.Fatalf("initial list: %v", err)
	}

	// 2. Simulate silent transport drop (dead TCP socket still in pool.sessions).
	srv.DropAllConnections()
	if _, err := sess1.FS.List(ctx, tmp); err == nil || !IsConnectionLostError(err) {
		t.Fatalf("expected connection lost error after server drop, got: %v", err)
	}

	// Concurrent Reconnect calls on the same stale session must dial only once.
	dialsBefore := srv.dials.Load()
	var wg sync.WaitGroup
	var reconnCount atomic.Int32
	results := make([]*ManagedSession, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			s, created, err := pool.Reconnect(ctx, site, sess1)
			results[idx] = s
			errs[idx] = err
			if created {
				reconnCount.Add(1)
			}
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent reconnect[%d]: %v", i, err)
		}
	}
	if results[0] == nil || results[0] != results[1] || results[0] == sess1 {
		t.Fatalf("expected both callers to receive the same fresh session")
	}
	if reconnCount.Load() != 1 || srv.dials.Load()-dialsBefore != 1 {
		t.Fatalf("expected exactly 1 reconnect dial, got created=%d dials=%d", reconnCount.Load(), srv.dials.Load()-dialsBefore)
	}
	if disconnects.Load() != 1 {
		t.Fatalf("expected onDisconnect to fire once when dropping stale session, got %d", disconnects.Load())
	}
	if _, err := results[0].FS.List(ctx, tmp); err != nil {
		t.Fatalf("list after stale reconnect: %v", err)
	}

	// 3. Simulate overnight drop where session was already evicted from pool.
	pool.disconnectIfCurrent(site.ID, results[0])
	if _, ok := pool.Get(site.ID); ok {
		t.Fatal("expected session to be evicted")
	}
	sess3, created, err := pool.Reconnect(ctx, site, nil)
	if err != nil || !created || sess3 == nil {
		t.Fatalf("reconnect after eviction failed: sess=%v created=%v err=%v", sess3, created, err)
	}
	if _, err := sess3.FS.List(ctx, tmp); err != nil {
		t.Fatalf("list after evicted reconnect: %v", err)
	}

	// 4. Pool.Connect must probe cached session liveness and transparently replace a dead one
	// instead of returning a zombie session that hangs ListDir.
	srv.DropAllConnections()
	dialsBeforeConnect := srv.dials.Load()
	sess4, err := pool.Connect(ctx, site, "")
	if err != nil {
		t.Fatalf("Connect after silent drop: %v", err)
	}
	if sess4 == sess3 {
		t.Fatalf("Connect returned stale zombie session instead of dialing a fresh one")
	}
	if srv.dials.Load()-dialsBeforeConnect != 1 {
		t.Fatalf("expected 1 fresh dial on Connect after silent drop, got %d", srv.dials.Load()-dialsBeforeConnect)
	}
	if _, err := sess4.FS.List(ctx, tmp); err != nil {
		t.Fatalf("list after Connect replacement: %v", err)
	}
}

func stringsTrimmedKey(pub ssh.PublicKey) string {
	return string(ssh.MarshalAuthorizedKey(pub))[:len(ssh.MarshalAuthorizedKey(pub))-1]
}
