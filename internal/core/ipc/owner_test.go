package ipc

import (
	"context"
	"encoding/json"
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
