package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOwnerElectionFocusRoutingAndFailover(t *testing.T) {
	appDir := t.TempDir()

	var customSeenPeer PeerIdentity
	hubA, err := Start(appDir, Handlers{
		HandleCustomRPC: func(ctx context.Context, method string, payload json.RawMessage, peer PeerIdentity) (any, string, error) {
			customSeenPeer = peer
			if method == "echo_win" {
				return map[string]string{"window": "A"}, "", nil
			}
			return nil, "unknown", nil
		},
	})
	if err != nil {
		t.Fatalf("start hubA: %v", err)
	}
	defer hubA.Close()

	if !hubA.IsOwner() {
		t.Fatal("expected first hubA to become Backend Control Owner")
	}

	hubB, err := Start(appDir, Handlers{
		HandleCustomRPC: func(ctx context.Context, method string, payload json.RawMessage, peer PeerIdentity) (any, string, error) {
			if method == "echo_win" {
				return map[string]string{"window": "B"}, "", nil
			}
			return nil, "unknown", nil
		},
	})
	if err != nil {
		t.Fatalf("start hubB: %v", err)
	}
	defer hubB.Close()

	if hubB.IsOwner() {
		t.Fatal("expected second hubB to remain non-owner while hubA is alive")
	}

	// Simulate user focusing Window B.
	hubB.ReportWindowFocus()

	deadline := time.Now().Add(2 * time.Second)
	var target WindowInfo
	for time.Now().Before(deadline) {
		win, _, rerr := hubA.ResolveTargetWindow("", "")
		if rerr == nil && win.WindowID == hubB.ID() {
			target = win
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if target.WindowID != hubB.ID() {
		t.Fatalf("expected active target window to follow focus to hubB (%s), got %+v", hubB.ID(), hubA.ListWindows())
	}

	// Owner forwards an RPC cleanly to active target Window B.
	var fwdResp map[string]string
	isSelf, code, err := hubA.ForwardToWindow(context.Background(), target.WindowID, "echo_win", nil, &fwdResp)
	if err != nil || isSelf || code != "" || fwdResp["window"] != "B" {
		t.Fatalf("forward to hubB failed: isSelf=%v code=%q err=%v resp=%v", isSelf, code, err, fwdResp)
	}

	// External client resolves owner and verifies SO_PEERCRED on Linux.
	var ownerResp map[string]string
	code, err = CallOwnerRPC(context.Background(), appDir, "echo_win", nil, &ownerResp)
	if err != nil || code != "" || ownerResp["window"] != "A" {
		t.Fatalf("CallOwnerRPC failed: code=%q err=%v resp=%v", code, err, ownerResp)
	}
	if !customSeenPeer.Verified {
		t.Fatalf("expected SO_PEERCRED verification on Linux")
	}

	// Explicit missing window must fail closed.
	if _, _, err := hubA.ResolveTargetWindow("nonexistent-window", ""); err == nil {
		t.Fatal("expected missing explicit window_id to fail closed")
	}

	// Closing Owner A allows surviving Window B to take over as Control Owner.
	_ = hubA.Close()
	if !hubB.TryClaimOwner() {
		t.Fatal("expected hubB to take over ownership after hubA closed")
	}
	if !hubB.IsOwner() {
		t.Fatal("expected hubB.IsOwner() == true after failover")
	}
	rec, err := ResolveLiveOwner(context.Background(), appDir)
	if err != nil || rec.WindowID != hubB.ID() {
		t.Fatalf("expected ResolveLiveOwner to point to hubB (%s), got %+v err=%v", hubB.ID(), rec, err)
	}
}

func TestOwnerProtocolVersionValidation(t *testing.T) {
	for _, proto := range []int{1, 999} {
		appDir := t.TempDir()
		ipcDir := resolveIPCDir(appDir)
		if err := os.MkdirAll(ipcDir, 0o700); err != nil {
			t.Fatal(err)
		}
		bad := OwnerRecord{
			Protocol:   proto,
			WindowID:   "win-old",
			PID:        os.Getpid(),
			UID:        os.Geteuid(),
			StartNonce: "nonce-1234",
			SocketName: "sock-1.sock",
			SocketPath: filepath.Join(ipcDir, "sock-1.sock"),
		}
		raw, _ := json.Marshal(bad)
		if err := os.WriteFile(filepath.Join(ipcDir, ownerFileName), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveLiveOwner(context.Background(), appDir); !errors.Is(err, ErrIncompatibleOwner) {
			t.Fatalf("proto=%d: expected ErrIncompatibleOwner, got %v", proto, err)
		}
		if code, err := CallOwnerRPC(context.Background(), appDir, "agent_call", nil, nil); code != "incompatible_owner" || !errors.Is(err, ErrIncompatibleOwner) {
			t.Fatalf("proto=%d: expected incompatible_owner code, got code=%q err=%v", proto, code, err)
		}
	}
}

func TestHeartbeatSpoofingRejected(t *testing.T) {
	appDir := t.TempDir()
	hub, err := Start(appDir, Handlers{})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()

	// Wrong PID claiming self socket must be rejected.
	err = CallSocketRPC(context.Background(), hub.sockPath, "window_heartbeat", windowHeartbeatPayload{
		WindowID:   "spoof-win",
		SocketName: hub.sockName,
		PID:        os.Getpid() + 99999,
		StartNonce: "spoof-nonce",
		FocusSeq:   99,
	}, nil)
	if err == nil {
		t.Fatal("expected heartbeat with mismatched PID to be rejected")
	}

	// Claiming existing owner WindowID with different StartNonce must be rejected.
	err = CallSocketRPC(context.Background(), hub.sockPath, "window_heartbeat", windowHeartbeatPayload{
		WindowID:   hub.ID(),
		SocketName: hub.sockName,
		PID:        os.Getpid(),
		StartNonce: "forged-nonce-different",
		FocusSeq:   999,
	}, nil)
	if err == nil {
		t.Fatal("expected spoofed heartbeat reusing existing WindowID with wrong nonce to be rejected")
	}
}

func TestCustomRPCCanceledOnClientDisconnect(t *testing.T) {
	appDir := t.TempDir()
	started := make(chan struct{})
	canceled := make(chan struct{})

	hub, err := Start(appDir, Handlers{
		HandleCustomRPC: func(ctx context.Context, method string, _ json.RawMessage, _ PeerIdentity) (any, string, error) {
			if method == "block_until_cancel" {
				close(started)
				<-ctx.Done()
				close(canceled)
				return nil, "canceled", ctx.Err()
			}
			return nil, "unknown", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()

	conn, err := net.Dial("unix", hub.sockPath)
	if err != nil {
		t.Fatal(err)
	}
	line, _ := encodeLine(wireMessage{Kind: "rpc", Method: "block_until_cancel"})
	if _, err := conn.Write(line); err != nil {
		t.Fatal(err)
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("RPC handler did not start")
	}

	// Abruptly close client socket; server RPC context must cancel promptly.
	_ = conn.Close()

	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected server HandleCustomRPC context to cancel when client disconnected")
	}
}
