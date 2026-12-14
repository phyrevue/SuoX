package auth

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zalando/go-keyring"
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

func TestSystemKeyringMigratesLegacyServiceEntries(t *testing.T) {
	storeMap := map[string]map[string]string{
		legacyKeyringService: {"site-legacy": "old-secret"},
		keyringService:       {},
	}
	origSet, origGet, origDel := keyringSetFn, keyringGetFn, keyringDeleteFn
	t.Cleanup(func() {
		keyringSetFn, keyringGetFn, keyringDeleteFn = origSet, origGet, origDel
	})
	keyringSetFn = func(service, user, password string) error {
		if storeMap[service] == nil {
			storeMap[service] = map[string]string{}
		}
		storeMap[service][user] = password
		return nil
	}
	keyringGetFn = func(service, user string) (string, error) {
		if m := storeMap[service]; m != nil {
			if v, ok := m[user]; ok {
				return v, nil
			}
		}
		return "", keyring.ErrNotFound
	}
	keyringDeleteFn = func(service, user string) error {
		if m := storeMap[service]; m != nil {
			if _, ok := m[user]; ok {
				delete(m, user)
				return nil
			}
		}
		return keyring.ErrNotFound
	}

	cs := NewCredentialStore(t.TempDir())
	if cs.Mode() != BackendSystemKeyring {
		t.Fatalf("expected BackendSystemKeyring, got %s", cs.Mode())
	}
	got, err := cs.Get("site-legacy")
	if err != nil || got != "old-secret" {
		t.Fatalf("Get legacy secret = %q, %v; want old-secret", got, err)
	}
	if storeMap[keyringService]["site-legacy"] != "old-secret" {
		t.Fatalf("expected secret migrated into %q service", keyringService)
	}
	if _, stillLegacy := storeMap[legacyKeyringService]["site-legacy"]; stillLegacy {
		t.Fatalf("expected legacy keyring entry removed after migration")
	}

	if err := cs.Delete("site-legacy"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := cs.Get("site-legacy"); err != ErrSecretMiss {
		t.Fatalf("expected ErrSecretMiss after delete, got %v", err)
	}
}
