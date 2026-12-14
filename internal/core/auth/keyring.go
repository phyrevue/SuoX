package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/zalando/go-keyring"
	"golang.org/x/crypto/argon2"
)

const (
	keyringService       = "suox"
	legacyKeyringService = "tuu-sftp"
)

var (
	keyringSetFn    = keyring.Set
	keyringGetFn    = keyring.Get
	keyringDeleteFn = keyring.Delete
)

var (
	ErrVaultLocked = errors.New("auth: local encrypted vault is locked; master password required")
	ErrSecretMiss  = errors.New("auth: secret not found")
)

type BackendMode string

const (
	BackendSystemKeyring BackendMode = "system_keyring"
	BackendLocalVault    BackendMode = "local_vault"
)

type vaultFile struct {
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

// CredentialStore prefers Linux Secret Service (go-keyring) and seamlessly falls back
// to an Argon2id + AES-256-GCM encrypted file on minimal Wayland/niri desktops without a keyring daemon.
type CredentialStore struct {
	mu        sync.RWMutex
	mode      BackendMode
	vaultPath string
	masterKey []byte
	// salt must stay paired with masterKey for the whole unlocked session;
	// regenerating it while keeping the old key would make the vault undecryptable.
	salt     []byte
	secrets  map[string]string
	unlocked bool
}

func NewCredentialStore(configDir string) *CredentialStore {
	cs := &CredentialStore{
		vaultPath: filepath.Join(configDir, "vault.enc"),
		secrets:   make(map[string]string),
	}
	// Probe system keyring availability safely.
	probeKey := "__suox_probe__"
	if err := keyringSetFn(keyringService, probeKey, "ok"); err == nil {
		_ = keyringDeleteFn(keyringService, probeKey)
		cs.mode = BackendSystemKeyring
		cs.unlocked = true
		return cs
	}
	cs.mode = BackendLocalVault
	return cs
}

func (c *CredentialStore) Mode() BackendMode {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.mode
}

func (c *CredentialStore) IsUnlocked() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.mode == BackendSystemKeyring || c.unlocked
}

func (c *CredentialStore) HasVaultFile() bool {
	_, err := os.Stat(c.vaultPath)
	return err == nil
}

// UnlockVault initializes or decrypts the local AES-256-GCM vault using the user's master password.
func (c *CredentialStore) UnlockVault(masterPassword string) error {
	if masterPassword == "" {
		return errors.New("master password cannot be empty")
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	raw, err := os.ReadFile(c.vaultPath)
	if errors.Is(err, os.ErrNotExist) {
		salt := make([]byte, 16)
		if _, err := io.ReadFull(rand.Reader, salt); err != nil {
			return err
		}
		key := deriveKey(masterPassword, salt)
		c.masterKey = key
		c.salt = salt
		c.secrets = make(map[string]string)
		c.unlocked = true
		return c.persistVaultLocked()
	}
	if err != nil {
		return err
	}

	var vf vaultFile
	if err := json.Unmarshal(raw, &vf); err != nil {
		return fmt.Errorf("parse vault: %w", err)
	}
	salt, err := base64.StdEncoding.DecodeString(vf.Salt)
	if err != nil {
		return err
	}
	nonce, err := base64.StdEncoding.DecodeString(vf.Nonce)
	if err != nil {
		return err
	}
	ct, err := base64.StdEncoding.DecodeString(vf.Ciphertext)
	if err != nil {
		return err
	}
	key := deriveKey(masterPassword, salt)
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return errors.New("invalid master password or corrupted vault")
	}
	secrets := make(map[string]string)
	if err := json.Unmarshal(plain, &secrets); err != nil {
		return err
	}
	c.masterKey = key
	c.salt = salt
	c.secrets = secrets
	c.unlocked = true
	return nil
}

func deriveKey(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 3, 64*1024, 4, 32)
}

func (c *CredentialStore) persistVaultLocked() error {
	if len(c.salt) == 0 {
		return errors.New("auth: vault salt missing; refusing to persist with a mismatched key")
	}
	if err := os.MkdirAll(filepath.Dir(c.vaultPath), 0o700); err != nil {
		return err
	}
	plain, err := json.Marshal(c.secrets)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(c.masterKey)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return err
	}
	ct := gcm.Seal(nil, nonce, plain, nil)
	vf := vaultFile{
		Salt:       base64.StdEncoding.EncodeToString(c.salt),
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(ct),
	}
	out, err := json.MarshalIndent(vf, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.vaultPath + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(out); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, c.vaultPath)
}

func (c *CredentialStore) Set(siteID, secret string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.mode == BackendSystemKeyring {
		if err := keyringSetFn(keyringService, siteID, secret); err != nil {
			return err
		}
		// Clean up any legacy pre-rename entry so a later delete cannot resurface stale secrets.
		_ = keyringDeleteFn(legacyKeyringService, siteID)
		return nil
	}
	if !c.unlocked {
		return ErrVaultLocked
	}
	prev, had := c.secrets[siteID]
	c.secrets[siteID] = secret
	if err := c.persistVaultLocked(); err != nil {
		if had {
			c.secrets[siteID] = prev
		} else {
			delete(c.secrets, siteID)
		}
		return err
	}
	return nil
}

func (c *CredentialStore) Get(siteID string) (string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if c.mode == BackendSystemKeyring {
		val, err := keyringGetFn(keyringService, siteID)
		if err == nil {
			return val, nil
		}
		if !errors.Is(err, keyring.ErrNotFound) {
			return "", err
		}
		// Transparently fall back to and migrate legacy pre-rename keyring entries.
		legacyVal, lerr := keyringGetFn(legacyKeyringService, siteID)
		if lerr != nil {
			if errors.Is(lerr, keyring.ErrNotFound) {
				return "", ErrSecretMiss
			}
			return "", lerr
		}
		if keyringSetFn(keyringService, siteID, legacyVal) == nil {
			_ = keyringDeleteFn(legacyKeyringService, siteID)
		}
		return legacyVal, nil
	}
	if !c.unlocked {
		return "", ErrVaultLocked
	}
	val, ok := c.secrets[siteID]
	if !ok {
		return "", ErrSecretMiss
	}
	return val, nil
}

func (c *CredentialStore) Delete(siteID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.mode == BackendSystemKeyring {
		err := keyringDeleteFn(keyringService, siteID)
		lerr := keyringDeleteFn(legacyKeyringService, siteID)
		if err != nil && !errors.Is(err, keyring.ErrNotFound) {
			return err
		}
		if lerr != nil && !errors.Is(lerr, keyring.ErrNotFound) {
			return lerr
		}
		return nil
	}
	if !c.unlocked {
		return ErrVaultLocked
	}
	prev, had := c.secrets[siteID]
	if !had {
		return nil
	}
	delete(c.secrets, siteID)
	if err := c.persistVaultLocked(); err != nil {
		c.secrets[siteID] = prev
		return err
	}
	return nil
}
