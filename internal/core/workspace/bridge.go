package workspace

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
)

const DefaultCommandTimeout = 5 * time.Second

// Structured error codes for workspace bridge operations.
const (
	ErrCodeUIUnavailable = "ui_unavailable"
	ErrCodeConflict      = "conflict"
	ErrCodeInvalidAction = "invalid_action"
)

// PaneTabSummary mirrors the essential state of one UI pane tab.
type PaneTabSummary struct {
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	EndpointID    string   `json:"endpointId"`
	SiteID        string   `json:"siteId,omitempty"`
	Path          string   `json:"path"`
	SelectedPaths []string `json:"selectedPaths"`
	Loading       bool     `json:"loading"`
	Error         string   `json:"error,omitempty"`
}

// LiveViewSummary captures the currently open LiveView floating window, if any.
type LiveViewSummary struct {
	EndpointID string `json:"endpointId"`
	Path       string `json:"path"`
	Name       string `json:"name"`
}

// Snapshot is the authoritative, revisioned view of a GUI window's workspace.
type Snapshot struct {
	Revision      int64            `json:"revision"`
	WindowID      string           `json:"windowId,omitempty"`
	ActiveSide    string           `json:"activeSide"`
	LeftActiveID  string           `json:"leftActiveId"`
	RightActiveID string           `json:"rightActiveId"`
	LeftTabs      []PaneTabSummary `json:"leftTabs"`
	RightTabs     []PaneTabSummary `json:"rightTabs"`
	LiveView      *LiveViewSummary `json:"liveView,omitempty"`
}

// Command is a serialized, idempotent UI mutation sent from Go to React.
type Command struct {
	CommandID    string   `json:"commandId"`
	BaseRevision int64    `json:"baseRevision,omitempty"`
	Action       string   `json:"action"`
	Side         string   `json:"side,omitempty"`
	TabID        string   `json:"tabId,omitempty"`
	EndpointID   string   `json:"endpointId,omitempty"`
	SiteID       string   `json:"siteId,omitempty"`
	Path         string   `json:"path,omitempty"`
	Paths        []string `json:"paths,omitempty"`
}

// CommandAck is returned by React after applying (or rejecting) a Command.
type CommandAck struct {
	CommandID string    `json:"commandId"`
	OK        bool      `json:"ok"`
	Revision  int64     `json:"revision"`
	Snapshot  *Snapshot `json:"snapshot,omitempty"`
	ErrorCode string    `json:"errorCode,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// Error carries a structured error code for callers (IPC / MCP).
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string {
	return e.Message
}

// ValidActions defines the exact set of v0.2 workspace commands.
var ValidActions = map[string]bool{
	"navigate_pane":   true,
	"open_tab":        true,
	"close_tab":       true,
	"select_paths":    true,
	"open_live_view":  true,
	"close_live_view": true,
	"focus_pane":      true,
}

// Bridge coordinates Go <-> React workspace snapshots and serialized command acks.
type Bridge struct {
	windowID string
	emit     func(eventName string, payload any)
	timeout  time.Duration

	cmdMu sync.Mutex // serializes outgoing UI mutations

	mu       sync.Mutex
	hasSnap  bool
	snapshot Snapshot
	waiters  map[string]chan CommandAck
}

func NewBridge(windowID string, emit func(eventName string, payload any)) *Bridge {
	return &Bridge{
		windowID: windowID,
		emit:     emit,
		timeout:  DefaultCommandTimeout,
		waiters:  make(map[string]chan CommandAck),
	}
}

func (b *Bridge) SetWindowID(windowID string) {
	b.mu.Lock()
	b.windowID = windowID
	if b.hasSnap {
		b.snapshot.WindowID = windowID
	}
	b.mu.Unlock()
}

func (b *Bridge) SetTimeout(d time.Duration) {
	if d > 0 {
		b.timeout = d
	}
}

// UpdateSnapshot records the latest snapshot pushed by the React UI.
func (b *Bridge) UpdateSnapshot(snap Snapshot) Snapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.hasSnap && snap.Revision < b.snapshot.Revision {
		return b.snapshot
	}
	if !b.hasSnap && snap.Revision == 0 {
		snap.Revision = 1
	}
	if b.windowID != "" {
		snap.WindowID = b.windowID
	}
	if snap.LeftTabs == nil {
		snap.LeftTabs = []PaneTabSummary{}
	}
	if snap.RightTabs == nil {
		snap.RightTabs = []PaneTabSummary{}
	}
	b.snapshot = snap
	b.hasSnap = true
	return b.snapshot
}

// Snapshot returns the most recent GUI workspace snapshot, or ui_unavailable if React has not synced yet.
func (b *Bridge) Snapshot() (Snapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.hasSnap {
		return Snapshot{}, &Error{Code: ErrCodeUIUnavailable, Message: "GUI workspace snapshot not ready"}
	}
	return b.snapshot, nil
}

// Execute serializes a UI command, checks BaseRevision, emits workspace:command, and waits for React's ack.
func (b *Bridge) Execute(ctx context.Context, cmd Command) (CommandAck, error) {
	if !ValidActions[cmd.Action] {
		return CommandAck{}, &Error{
			Code:    ErrCodeInvalidAction,
			Message: fmt.Sprintf("unsupported workspace action %q", cmd.Action),
		}
	}
	if b.emit == nil {
		return CommandAck{}, &Error{Code: ErrCodeUIUnavailable, Message: "UI event channel unavailable"}
	}

	b.cmdMu.Lock()
	defer b.cmdMu.Unlock()

	b.mu.Lock()
	if !b.hasSnap {
		b.mu.Unlock()
		return CommandAck{}, &Error{Code: ErrCodeUIUnavailable, Message: "GUI workspace not initialized"}
	}
	if cmd.BaseRevision > 0 && cmd.BaseRevision != b.snapshot.Revision {
		cur := b.snapshot.Revision
		b.mu.Unlock()
		return CommandAck{}, &Error{
			Code:    ErrCodeConflict,
			Message: fmt.Sprintf("stale workspace revision %d (current %d)", cmd.BaseRevision, cur),
		}
	}
	if cmd.CommandID == "" {
		cmd.CommandID = "wcmd-" + uuid.NewString()
	}
	ch := make(chan CommandAck, 1)
	b.waiters[cmd.CommandID] = ch
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		delete(b.waiters, cmd.CommandID)
		b.mu.Unlock()
	}()

	b.emit("workspace:command", cmd)

	timer := time.NewTimer(b.timeout)
	defer timer.Stop()

	select {
	case ack := <-ch:
		if !ack.OK {
			code := ack.ErrorCode
			if code == "" {
				code = "workspace_command_failed"
			}
			msg := ack.Error
			if msg == "" {
				msg = code
			}
			return ack, &Error{Code: code, Message: msg}
		}
		return ack, nil
	case <-timer.C:
		return CommandAck{}, &Error{Code: ErrCodeUIUnavailable, Message: "timed out waiting for GUI workspace acknowledgment"}
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.Canceled) {
			return CommandAck{}, &Error{Code: "canceled", Message: "workspace command canceled"}
		}
		return CommandAck{}, &Error{Code: ErrCodeUIUnavailable, Message: ctx.Err().Error()}
	}
}

// Ack resolves a pending workspace command with React's result.
func (b *Bridge) Ack(ack CommandAck) {
	if ack.Snapshot != nil {
		updated := b.UpdateSnapshot(*ack.Snapshot)
		ack.Snapshot = &updated
		ack.Revision = updated.Revision
	}
	b.mu.Lock()
	ch, ok := b.waiters[ack.CommandID]
	b.mu.Unlock()
	if ok {
		select {
		case ch <- ack:
		default:
		}
	}
}
