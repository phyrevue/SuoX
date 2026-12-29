//go:build linux

package ipc

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
)

// PeerIdentity captures OS-verified peer credentials from a Unix domain socket.
type PeerIdentity struct {
	PID      int
	UID      uint32
	GID      uint32
	Verified bool
}

// verifyPeerCred reads SO_PEERCRED on Linux and rejects any peer whose UID does
// not match the current effective user ID.
func verifyPeerCred(conn net.Conn) (PeerIdentity, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return PeerIdentity{}, errors.New("ipc: non-unix connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return PeerIdentity{}, fmt.Errorf("ipc: syscall conn: %w", err)
	}
	var (
		ucred   *syscall.Ucred
		ctrlErr error
	)
	if err := raw.Control(func(fd uintptr) {
		ucred, ctrlErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return PeerIdentity{}, fmt.Errorf("ipc: control fd: %w", err)
	}
	if ctrlErr != nil {
		return PeerIdentity{}, fmt.Errorf("ipc: SO_PEERCRED: %w", ctrlErr)
	}
	expectedUID := uint32(os.Geteuid())
	if ucred.Uid != expectedUID {
		return PeerIdentity{}, fmt.Errorf("ipc: peer uid %d denied (expected %d)", ucred.Uid, expectedUID)
	}
	return PeerIdentity{
		PID:      int(ucred.Pid),
		UID:      ucred.Uid,
		GID:      ucred.Gid,
		Verified: true,
	}, nil
}
