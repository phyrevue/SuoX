package sshpool

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

type HostKeyStatus string

const (
	HostKeyTrusted   HostKeyStatus = "trusted"
	HostKeyUntrusted HostKeyStatus = "untrusted"
	HostKeyMismatch  HostKeyStatus = "mismatch"
)

// HostKeyError is returned when a remote server's SSH host key is unknown or changed.
type HostKeyError struct {
	Status      HostKeyStatus `json:"status"`
	Host        string        `json:"host"`
	Port        int           `json:"port"`
	KeyType     string        `json:"keyType"`
	Fingerprint string        `json:"fingerprint"`
	Authorized  string        `json:"authorizedKey"`
	KnownLine   string        `json:"knownHostLine"`
}

func (e *HostKeyError) Error() string {
	if e.Status == HostKeyMismatch {
		return fmt.Sprintf("SSH host key MISMATCH for %s:%d (%s %s) — possible MITM attack", e.Host, e.Port, e.KeyType, e.Fingerprint)
	}
	return fmt.Sprintf("untrusted SSH host key for %s:%d (%s %s)", e.Host, e.Port, e.KeyType, e.Fingerprint)
}

type KnownHostsManager struct {
	mu   sync.Mutex
	path string
	// pending holds untrusted-host prompts awaiting explicit user confirmation,
	// keyed by host:port. TrustHostLine only accepts lines matching a pending prompt.
	pending map[string]HostKeyError
}

func NewKnownHostsManager(path string) *KnownHostsManager {
	if path == "" {
		home, _ := os.UserHomeDir()
		path = filepath.Join(home, ".ssh", "known_hosts")
	}
	return &KnownHostsManager{path: path, pending: make(map[string]HostKeyError)}
}

func (m *KnownHostsManager) Path() string {
	return m.path
}

// FormatKnownHostLine builds an exact OpenSSH SSH_KNOWN_HOSTS_FILE_FORMAT entry
// with hostname, optional non-22 port brackets, key type, and base64 public key.
func FormatKnownHostLine(host string, port int, pub ssh.PublicKey) string {
	addr := host
	if port != 0 && port != 22 {
		addr = fmt.Sprintf("[%s]:%d", host, port)
	}
	return fmt.Sprintf("%s %s", addr, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))))
}

func (m *KnownHostsManager) HostKeyCallback(host string, port int) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		m.mu.Lock()
		defer m.mu.Unlock()

		fp := ssh.FingerprintSHA256(key)
		authKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
		knownLine := FormatKnownHostLine(host, port, key)
		promptKey := net.JoinHostPort(host, strconv.Itoa(port))
		untrusted := &HostKeyError{
			Status:      HostKeyUntrusted,
			Host:        host,
			Port:        port,
			KeyType:     key.Type(),
			Fingerprint: fp,
			Authorized:  authKey,
			KnownLine:   knownLine,
		}

		if _, err := os.Stat(m.path); errors.Is(err, os.ErrNotExist) {
			m.pending[promptKey] = *untrusted
			return untrusted
		}

		cb, err := knownhosts.New(m.path)
		if err != nil {
			return fmt.Errorf("load known_hosts: %w", err)
		}

		addr := net.JoinHostPort(host, strconv.Itoa(port))
		err = cb(addr, remote, key)
		if err == nil {
			delete(m.pending, promptKey)
			return nil
		}

		var keyErr *knownhosts.KeyError
		if errors.As(err, &keyErr) {
			if len(keyErr.Want) > 0 {
				return &HostKeyError{
					Status:      HostKeyMismatch,
					Host:        host,
					Port:        port,
					KeyType:     key.Type(),
					Fingerprint: fp,
					Authorized:  authKey,
					KnownLine:   knownLine,
				}
			}
			m.pending[promptKey] = *untrusted
			return untrusted
		}
		return err
	}
}

// TrustHostLine appends a host key entry only when it exactly matches a pending
// untrusted-host prompt issued by HostKeyCallback; arbitrary lines are rejected.
func (m *KnownHostsManager) TrustHostLine(knownLine string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	knownLine = strings.TrimSpace(knownLine)
	if knownLine == "" || strings.ContainsAny(knownLine, "\r\n") {
		return errors.New("known_hosts entry must be a single non-empty line")
	}
	fields := strings.Fields(knownLine)
	if len(fields) != 3 || strings.HasPrefix(fields[0], "@") {
		return errors.New("unsupported known_hosts entry format")
	}
	if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(fields[1] + " " + fields[2])); err != nil {
		return fmt.Errorf("invalid host key: %w", err)
	}
	matchedAddr := ""
	for addr, prompt := range m.pending {
		if prompt.KnownLine == knownLine {
			matchedAddr = addr
			break
		}
	}
	if matchedAddr == "" {
		return errors.New("no pending host key confirmation matches this line")
	}
	if err := os.MkdirAll(filepath.Dir(m.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(m.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteString(knownLine + "\n"); err != nil {
		return err
	}
	delete(m.pending, matchedAddr)
	return nil
}
