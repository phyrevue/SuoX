package sshpool

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"path/filepath"
	"sync"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"tuu-sftp/internal/core/store"
)

// startTestSSHServer runs an in-process SSH server with password auth and the
// SFTP subsystem; exec requests are refused (SFTP-only account).
func startTestSSHServer(t *testing.T) (int, ssh.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
			return &ssh.Permissions{}, nil
		},
	}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				sconn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
				if err != nil {
					_ = conn.Close()
					return
				}
				go ssh.DiscardRequests(reqs)
				go func() {
					for newChan := range chans {
						if newChan.ChannelType() != "session" {
							_ = newChan.Reject(ssh.UnknownChannelType, "unsupported")
							continue
						}
						ch, creqs, err := newChan.Accept()
						if err != nil {
							continue
						}
						go func(ch ssh.Channel, creqs <-chan *ssh.Request) {
							defer ch.Close()
							for req := range creqs {
								if req.Type == "subsystem" && len(req.Payload) >= 4 && string(req.Payload[4:]) == "sftp" {
									_ = req.Reply(true, nil)
									srv, err := sftp.NewServer(ch)
									if err == nil {
										_ = srv.Serve()
									}
									return
								}
								_ = req.Reply(false, nil)
							}
						}(ch, creqs)
					}
					_ = sconn.Close()
				}()
			}(conn)
		}
	}()
	hostPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return ln.Addr().(*net.TCPAddr).Port, hostPub
}

func testPoolAndSite(t *testing.T) (*Pool, store.Site) {
	t.Helper()
	port, hostPub := startTestSSHServer(t)
	kh := NewKnownHostsManager(filepath.Join(t.TempDir(), "known_hosts"))
	prompt := promptUntrusted(t, kh, "127.0.0.1", port, hostPub)
	if err := kh.TrustHostLine(prompt.KnownLine); err != nil {
		t.Fatal(err)
	}
	p := NewPool(nil, kh)
	t.Cleanup(p.CloseAll)
	site := store.Site{
		ID:       "site-1",
		Host:     "127.0.0.1",
		Port:     port,
		Username: "tester",
		AuthType: store.AuthPassword,
	}
	return p, site
}

func TestConcurrentConnectYieldsSingleSession(t *testing.T) {
	p, site := testPoolAndSite(t)
	const n = 8
	sessions := make([]*ManagedSession, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sessions[i], errs[i] = p.Connect(t.Context(), site, "pw")
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("connect %d: %v", i, err)
		}
		if sessions[i] != sessions[0] {
			t.Fatalf("concurrent connects produced distinct sessions (leaked connection)")
		}
	}
	p.Disconnect(site.ID)
	if _, ok := p.Get(site.ID); ok {
		t.Fatal("session must be gone after disconnect")
	}
}

func TestStaleKeepaliveCannotDisconnectNewerSession(t *testing.T) {
	p, site := testPoolAndSite(t)
	old, err := p.Connect(t.Context(), site, "pw")
	if err != nil {
		t.Fatal(err)
	}
	p.Disconnect(site.ID)
	fresh, err := p.Connect(t.Context(), site, "pw")
	if err != nil {
		t.Fatal(err)
	}
	if old == fresh {
		t.Fatal("expected a new session after reconnect")
	}
	if p.disconnectIfCurrent(site.ID, old) {
		t.Fatal("stale session must not disconnect the current one")
	}
	if cur, ok := p.Get(site.ID); !ok || cur != fresh {
		t.Fatal("newer session must remain registered")
	}
}

func TestValidateRemoteRemovePath(t *testing.T) {
	for _, bad := range []string{"", "/", "///", ".", "..", "relative/dir", "/a/.."} {
		if got, err := validateRemoteRemovePath(bad); err == nil {
			t.Fatalf("validateRemoteRemovePath(%q) unexpectedly succeeded with %q", bad, got)
		}
	}
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"/work/Si2_000/tmp", "/work/Si2_000/tmp"},
		{"/work/Si2_000/tmp/", "/work/Si2_000/tmp"},
		{"/work/dir with 'quotes' & spaces/-weird", "/work/dir with 'quotes' & spaces/-weird"},
		{"/work/line1\nline2", "/work/line1\nline2"},
	} {
		got, err := validateRemoteRemovePath(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("validateRemoteRemovePath(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}
}
