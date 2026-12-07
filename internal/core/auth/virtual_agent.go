package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// EphemeralAgent holds a single in-memory Ed25519 keypair scoped exclusively to one S2S transfer task.
// Private key bytes never touch disk on either the local machine or any remote server.
type EphemeralAgent struct {
	mu        sync.Mutex
	tag       string
	privKey   ed25519.PrivateKey
	pubKey    ssh.PublicKey
	keyring   agent.Agent
	destroyed bool
}

func NewEphemeralAgent(tag string) (*EphemeralAgent, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ephemeral ed25519 key: %w", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		zeroBytes(priv)
		return nil, fmt.Errorf("marshal ephemeral ssh public key: %w", err)
	}
	kr := agent.NewKeyring()
	if err := kr.Add(agent.AddedKey{
		PrivateKey: priv,
		Comment:    tag,
	}); err != nil {
		zeroBytes(priv)
		return nil, fmt.Errorf("add ephemeral key to virtual agent: %w", err)
	}
	return &EphemeralAgent{
		tag:     tag,
		privKey: priv,
		pubKey:  sshPub,
		keyring: kr,
	}, nil
}

func (e *EphemeralAgent) Tag() string {
	return e.tag
}

func (e *EphemeralAgent) PublicKey() ssh.PublicKey {
	return e.pubKey
}

func (e *EphemeralAgent) AuthorizedKeyBody() string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(e.pubKey)))
}

func (e *EphemeralAgent) Agent() agent.Agent {
	return e.keyring
}

// AttachToDedicatedClient registers this isolated virtual agent on a task-dedicated *ssh.Client.
// IMPORTANT: Must NEVER be called on a pooled/shared *ssh.Client because ForwardToAgent installs
// a single per-client handler for "auth-agent@openssh.com".
func (e *EphemeralAgent) AttachToDedicatedClient(dedicatedClient *ssh.Client) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.destroyed {
		return fmt.Errorf("ephemeral agent %q already destroyed", e.tag)
	}
	return agent.ForwardToAgent(dedicatedClient, e.keyring)
}

// Destroy removes the key from the in-memory keyring and zeroes private key memory.
func (e *EphemeralAgent) Destroy() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.destroyed {
		return
	}
	e.destroyed = true
	if e.keyring != nil {
		_ = e.keyring.RemoveAll()
	}
	zeroBytes(e.privKey)
	e.privKey = nil
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
