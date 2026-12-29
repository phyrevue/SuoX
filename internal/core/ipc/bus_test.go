package ipc

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"suox/internal/core/store"
	"suox/internal/core/transfer"
)

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", msg)
}

func TestHubCrossWindowProgressTasksChangedAndControlRPC(t *testing.T) {
	appDir := t.TempDir()

	var (
		aPaused   atomic.Bool
		aCanceled atomic.Bool
		bProgress []transfer.ProgressEvent
		bMu       sync.Mutex
		bChanged  atomic.Int32
		bPeerLost atomic.Int32
	)

	hubA, err := Start(appDir, Handlers{
		RunningTasks: func() map[string]transfer.ProgressEvent {
			return map[string]transfer.ProgressEvent{
				"task-a1": {
					TaskID:           "task-a1",
					State:            store.StateTransferring,
					RouteMode:        store.RouteS2SPush,
					TransferredBytes: 512,
					TotalBytes:       1024,
					BytesPerSec:      256,
				},
			}
		},
		PauseTask: func(taskID string) (bool, error) {
			if taskID != "task-a1" {
				return false, nil
			}
			aPaused.Store(true)
			return true, nil
		},
		CancelTask: func(taskID string) (bool, error) {
			if taskID != "task-a1" {
				return false, nil
			}
			aCanceled.Store(true)
			return true, nil
		},
	})
	if err != nil {
		t.Fatalf("start hubA: %v", err)
	}
	defer hubA.Close()

	hubB, err := Start(appDir, Handlers{
		OnProgress: func(ev transfer.ProgressEvent) {
			bMu.Lock()
			bProgress = append(bProgress, ev)
			bMu.Unlock()
		},
		OnTasksChanged: func() {
			bChanged.Add(1)
		},
		OnPeerLost: func() {
			bPeerLost.Add(1)
		},
	})
	if err != nil {
		t.Fatalf("start hubB: %v", err)
	}
	defer hubB.Close()

	// Hub B discovers Hub A's running task snapshot via RPC.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ext := hubB.ExternalRunningTasks(ctx)
	got, ok := ext["task-a1"]
	if !ok || got.TransferredBytes != 512 || got.TotalBytes != 1024 || got.State != store.StateTransferring {
		t.Fatalf("unexpected ExternalRunningTasks: %+v", ext)
	}

	// Wait until Hub A has learned about Hub B from hello handshake.
	waitUntil(t, 2*time.Second, func() bool {
		hubA.mu.Lock()
		defer hubA.mu.Unlock()
		return len(hubA.peers) > 0
	}, "hubA discovers hubB")

	// BroadcastProgress flows from A to B.
	hubA.BroadcastProgress(transfer.ProgressEvent{
		TaskID:           "task-a1",
		State:            store.StateTransferring,
		RouteMode:        store.RouteS2SPush,
		TransferredBytes: 768,
		TotalBytes:       1024,
		BytesPerSec:      512,
	})
	waitUntil(t, 2*time.Second, func() bool {
		bMu.Lock()
		defer bMu.Unlock()
		return len(bProgress) > 0 && bProgress[len(bProgress)-1].TransferredBytes == 768
	}, "hubB receives progress from hubA")

	// BroadcastTasksChanged flows from A to B.
	hubA.BroadcastTasksChanged()
	waitUntil(t, 2*time.Second, func() bool {
		return bChanged.Load() >= 1
	}, "hubB receives tasks_changed from hubA")

	// PauseRemoteTask routes to Hub A for owned task and returns handled=false for unknown task.
	handled, err := hubB.PauseRemoteTask(ctx, "unknown-task")
	if err != nil || handled {
		t.Fatalf("PauseRemoteTask(unknown) = (%v, %v), want (false, nil)", handled, err)
	}
	handled, err = hubB.PauseRemoteTask(ctx, "task-a1")
	if err != nil || !handled || !aPaused.Load() {
		t.Fatalf("PauseRemoteTask(task-a1) = (%v, %v, paused=%v), want (true, nil, true)", handled, err, aPaused.Load())
	}

	// CancelRemoteTask routes to Hub A.
	handled, err = hubB.CancelRemoteTask(ctx, "task-a1")
	if err != nil || !handled || !aCanceled.Load() {
		t.Fatalf("CancelRemoteTask(task-a1) = (%v, %v, canceled=%v), want (true, nil, true)", handled, err, aCanceled.Load())
	}

	// Closing Hub A returns promptly (does not block on inbound conns) and notifies Hub B of peer loss.
	closeDone := make(chan error, 1)
	go func() {
		closeDone <- hubA.Close()
	}()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("hubA.Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("hubA.Close timed out (possible deadlock on active inbound connection)")
	}

	waitUntil(t, 2*time.Second, func() bool {
		return bPeerLost.Load() >= 1
	}, "hubB observes hubA peer loss")
}

func TestHubResolvesShortIPCDirForLongAppDir(t *testing.T) {
	longDir := filepath.Join(t.TempDir(), "very-long-segment-1", "very-long-segment-2", "very-long-segment-3", "very-long-segment-4")
	if err := os.MkdirAll(longDir, 0o700); err != nil {
		t.Fatal(err)
	}
	h, err := Start(longDir, Handlers{})
	if err != nil {
		t.Fatalf("Start with long appDir failed: %v", err)
	}
	defer h.Close()
	if len(h.sockPath) > maxSockPathLen {
		t.Fatalf("sockPath too long (%d): %s", len(h.sockPath), h.sockPath)
	}
}
