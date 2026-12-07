package sshpool

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func testHostKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func promptUntrusted(t *testing.T, m *KnownHostsManager, host string, port int, key ssh.PublicKey) *HostKeyError {
	t.Helper()
	cb := m.HostKeyCallback(host, port)
	addr := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: port}
	err := cb(fmt.Sprintf("%s:%d", host, port), addr, key)
	var hkErr *HostKeyError
	if !errors.As(err, &hkErr) || hkErr.Status != HostKeyUntrusted {
		t.Fatalf("expected untrusted prompt, got %v", err)
	}
	return hkErr
}

func TestTrustHostLineRequiresPendingPrompt(t *testing.T) {
	m := NewKnownHostsManager(filepath.Join(t.TempDir(), "known_hosts"))
	key := testHostKey(t)
	prompt := promptUntrusted(t, m, "example.com", 22, key)

	if err := m.TrustHostLine(prompt.KnownLine); err != nil {
		t.Fatalf("trust pending line: %v", err)
	}
	raw, err := os.ReadFile(m.Path())
	if err != nil || strings.TrimSpace(string(raw)) != prompt.KnownLine {
		t.Fatalf("known_hosts content mismatch: %q err=%v", string(raw), err)
	}
	if err := m.TrustHostLine(prompt.KnownLine); err == nil {
		t.Fatal("consumed prompt must not be trustable twice")
	}
	cb := m.HostKeyCallback("example.com", 22)
	addr := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 22}
	if err := cb("example.com:22", addr, key); err != nil {
		t.Fatalf("trusted key must verify: %v", err)
	}
}

func TestTrustHostLineRejectsArbitraryContent(t *testing.T) {
	m := NewKnownHostsManager(filepath.Join(t.TempDir(), "known_hosts"))
	key := testHostKey(t)
	promptUntrusted(t, m, "example.com", 22, key)

	other := testHostKey(t)
	cases := []string{
		"",
		"evil.com " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(other))),
		promptLineWithNewline(t, m, key),
		"@cert-authority example.com " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))),
		"example.com ssh-ed25519 not-base64",
	}
	for _, line := range cases {
		if err := m.TrustHostLine(line); err == nil {
			t.Fatalf("line %q must be rejected", line)
		}
	}
	if _, err := os.Stat(m.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected lines must not create known_hosts, err=%v", err)
	}
}

func promptLineWithNewline(t *testing.T, m *KnownHostsManager, key ssh.PublicKey) string {
	t.Helper()
	line := FormatKnownHostLine("example.com", 22, key)
	return line + "\nattacker.com " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

func TestMismatchPromptCannotBeTrusted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	m := NewKnownHostsManager(path)
	oldKey := testHostKey(t)
	if err := os.WriteFile(path, []byte(FormatKnownHostLine("example.com", 22, oldKey)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	newKey := testHostKey(t)
	cb := m.HostKeyCallback("example.com", 22)
	addr := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 22}
	err := cb("example.com:22", addr, newKey)
	var hkErr *HostKeyError
	if !errors.As(err, &hkErr) || hkErr.Status != HostKeyMismatch {
		t.Fatalf("expected mismatch, got %v", err)
	}
	if err := m.TrustHostLine(hkErr.KnownLine); err == nil {
		t.Fatal("mismatched key must never be trustable through TrustHostLine")
	}
}
