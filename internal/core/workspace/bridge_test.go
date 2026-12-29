package workspace

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBridgeSnapshotRevisionConflictAndAck(t *testing.T) {
	var emitted []Command
	var bridge *Bridge
	bridge = NewBridge("win-1", func(eventName string, payload any) {
		if eventName == "workspace:command" {
			cmd := payload.(Command)
			emitted = append(emitted, cmd)
			go func() {
				bridge.Ack(CommandAck{
					CommandID: cmd.CommandID,
					OK:        true,
					Revision:  2,
					Snapshot: &Snapshot{
						Revision:      2,
						ActiveSide:    "right",
						LeftActiveID:  "l1",
						RightActiveID: "r1",
					},
				})
			}()
		}
	})
	bridge.SetTimeout(500 * time.Millisecond)

	// Uninitialized UI returns ui_unavailable.
	if _, err := bridge.Snapshot(); err == nil {
		t.Fatal("expected ui_unavailable before first snapshot")
	}

	snap := bridge.UpdateSnapshot(Snapshot{
		Revision:      1,
		ActiveSide:    "left",
		LeftActiveID:  "l1",
		RightActiveID: "r1",
	})
	if snap.WindowID != "win-1" || snap.Revision != 1 {
		t.Fatalf("unexpected initial snapshot: %+v", snap)
	}

	// Stale base revision fails with conflict without emitting command.
	_, err := bridge.Execute(context.Background(), Command{
		Action:       "focus_pane",
		Side:         "right",
		BaseRevision: 99,
	})
	var wsErr *Error
	if !errors.As(err, &wsErr) || wsErr.Code != ErrCodeConflict {
		t.Fatalf("expected conflict error, got %v", err)
	}
	if len(emitted) != 0 {
		t.Fatalf("expected no emitted event on conflict")
	}

	// Valid command succeeds and updates snapshot.
	ack, err := bridge.Execute(context.Background(), Command{
		Action:       "focus_pane",
		Side:         "right",
		BaseRevision: 1,
	})
	if err != nil || !ack.OK || ack.Revision != 2 {
		t.Fatalf("expected successful command ack, got ack=%+v err=%v", ack, err)
	}
	after, err := bridge.Snapshot()
	if err != nil || after.ActiveSide != "right" || after.Revision != 2 {
		t.Fatalf("unexpected updated snapshot: %+v err=%v", after, err)
	}
}

func TestBridgeCommandTimeoutReturnsUIUnavailable(t *testing.T) {
	bridge := NewBridge("win-1", func(string, any) {
		// Deliberately never ack.
	})
	bridge.SetTimeout(60 * time.Millisecond)
	bridge.UpdateSnapshot(Snapshot{Revision: 1, ActiveSide: "left"})

	_, err := bridge.Execute(context.Background(), Command{
		Action: "focus_pane",
		Side:   "right",
	})
	var wsErr *Error
	if !errors.As(err, &wsErr) || wsErr.Code != ErrCodeUIUnavailable {
		t.Fatalf("expected ui_unavailable timeout, got %v", err)
	}
}

func TestBridgeRejectsOutOfOrderSnapshot(t *testing.T) {
	b := NewBridge("win-1", nil)
	b.UpdateSnapshot(Snapshot{Revision: 10, ActiveSide: "left"})
	b.UpdateSnapshot(Snapshot{Revision: 12, ActiveSide: "right"})
	got := b.UpdateSnapshot(Snapshot{Revision: 11, ActiveSide: "left"})
	if got.Revision != 12 || got.ActiveSide != "right" {
		t.Fatalf("stale snapshot regressed state: %+v", got)
	}
}
