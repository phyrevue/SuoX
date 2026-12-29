//go:build !linux

package ipc

import (
	"net"
	"os"
)

// PeerIdentity captures OS-verified peer credentials when supported by the OS.
type PeerIdentity struct {
	PID      int
	UID      uint32
	GID      uint32
	Verified bool
}

func verifyPeerCred(_ net.Conn) (PeerIdentity, error) {
	return PeerIdentity{
		UID:      uint32(os.Geteuid()),
		Verified: false,
	}, nil
}
