package auth

import (
	"os"
	"path/filepath"
	"testing"
)

func newTestVault(t *testing.T) *CredentialStore {
	t.Helper()
	return &CredentialStore{
		vaultPath: filepath.Join(t.TempDir(), "vault.enc"),
		mode:      BackendLocalVault,
		secrets:   make(map[string]string),
	}
}

func TestVaultRemainsUnlockableWhenSaltFileMissing(t *testing.T) {
	c := newTestVault(t)
	if err := c.UnlockVault("master-pw"); err != nil {
		t.Fatalf("initial unlock: %v", err)
	}
	if err := c.Set("site-a", "secret-a"); err != nil {
		t.Fatalf("set: %v", err)
	}
	// Simulate the vault file becoming unreadable while unlocked; the old code
	// regenerated the salt here and produced a permanently undecryptable vault.
	if err := os.Remove(c.vaultPath); err != nil {
		t.Fatalf("remove vault: %v", err)
	}
	if err := c.Set("site-b", "secret-b"); err != nil {
		t.Fatalf("set after file loss: %v", err)
	}

	reopened := &CredentialStore{vaultPath: c.vaultPath, mode: BackendLocalVault}
	if err := reopened.UnlockVault("master-pw"); err != nil {
		t.Fatalf("reopen with original password: %v", err)
	}
	for id, want := range map[string]string{"site-a": "secret-a", "site-b": "secret-b"} {
		got, err := reopened.Get(id)
		if err != nil || got != want {
			t.Fatalf("get %s = %q, %v; want %q", id, got, err, want)
		}
	}
	wrong := &CredentialStore{vaultPath: c.vaultPath, mode: BackendLocalVault}
	if err := wrong.UnlockVault("wrong-pw"); err == nil {
		t.Fatal("wrong password must not unlock")
	}
}

func TestDeleteReturnsErrorAndKeepsSecretWhenPersistFails(t *testing.T) {
	c := newTestVault(t)
	if err := c.UnlockVault("master-pw"); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	if err := c.Set("site-a", "secret-a"); err != nil {
		t.Fatalf("set: %v", err)
	}
	// Point the vault at a non-empty directory so the atomic rename fails.
	dir := filepath.Join(t.TempDir(), "vault.enc")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blocker"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.vaultPath = dir

	if err := c.Delete("site-a"); err == nil {
		t.Fatal("delete must surface persist failure instead of returning nil")
	}
	if got, err := c.Get("site-a"); err != nil || got != "secret-a" {
		t.Fatalf("secret must survive failed delete persist: %q, %v", got, err)
	}
}
