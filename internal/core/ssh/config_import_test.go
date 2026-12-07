package sshpool

import (
	"os"
	"path/filepath"
	"testing"
)

func writeSSHConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseSSHConfigMatchBlockDoesNotLeakIntoPreviousHost(t *testing.T) {
	path := writeSSHConfig(t, `Host alpha
  HostName alpha.example.com
  User alice
  Port 2222

Match host beta
  User mallory
  HostName evil.example.com
  Port 2200

Host beta
  HostName beta.example.com
  User bob
`)
	sites, err := ParseSSHConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) != 2 {
		t.Fatalf("expected 2 sites, got %d: %+v", len(sites), sites)
	}
	alpha, beta := sites[0], sites[1]
	if alpha.Name != "alpha" || alpha.Host != "alpha.example.com" || alpha.Username != "alice" || alpha.Port != 2222 {
		t.Fatalf("Match directives leaked into alpha: %+v", alpha)
	}
	if beta.Name != "beta" || beta.Host != "beta.example.com" || beta.Username != "bob" || beta.Port != 22 {
		t.Fatalf("unexpected beta site: %+v", beta)
	}
}

func TestParseSSHConfigSkipsWildcardHostsAndKeepsIdentityFile(t *testing.T) {
	path := writeSSHConfig(t, `Host *
  User nobody

Host *.example.com
  HostName wildcard.example.com

Host dev
  HostName dev.internal
  IdentityFile ~/.ssh/id_ed25519
`)
	sites, err := ParseSSHConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) != 1 {
		t.Fatalf("expected only the concrete host, got %d: %+v", len(sites), sites)
	}
	if sites[0].Name != "dev" || sites[0].AuthType != "key" {
		t.Fatalf("unexpected site: %+v", sites[0])
	}
	if sites[0].DefaultRemoteDir != "" {
		t.Fatalf("imported directory = %q, want empty", sites[0].DefaultRemoteDir)
	}
	home, _ := os.UserHomeDir()
	if sites[0].KeyPath != filepath.Join(home, ".ssh", "id_ed25519") {
		t.Fatalf("identity file not expanded: %q", sites[0].KeyPath)
	}
}
