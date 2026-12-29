package main

import (
	"context"
	"encoding/json"
	"errors"

	"suox/internal/core/ipc"
	"suox/internal/core/workspace"
)

// UpdateWorkspaceSnapshot is called by the React UI whenever tabs, active pane,
// selection, or LiveView state changes so Agent tools read fresh state.
func (a *App) UpdateWorkspaceSnapshot(snap workspace.Snapshot) workspace.Snapshot {
	if a.wsBridge == nil {
		return snap
	}
	return a.wsBridge.UpdateSnapshot(snap)
}

// GetWorkspaceState returns the latest revisioned workspace snapshot for this window.
func (a *App) GetWorkspaceState() (workspace.Snapshot, error) {
	if a.wsBridge == nil {
		return workspace.Snapshot{}, errors.New("workspace bridge not initialized")
	}
	return a.wsBridge.Snapshot()
}

// AckWorkspaceCommand is called by React after processing a workspace:command event.
func (a *App) AckWorkspaceCommand(ack workspace.CommandAck) {
	if a.wsBridge != nil {
		a.wsBridge.Ack(ack)
	}
}

// ReportWindowFocus notifies the Backend Control Owner that this GUI window received focus.
func (a *App) ReportWindowFocus() {
	if a.ipc != nil {
		a.ipc.ReportWindowFocus()
	}
}

// handleIPCWorkspaceRPC handles workspace RPCs directed to this specific GUI window.
func (a *App) handleIPCWorkspaceRPC(ctx context.Context, method string, payload json.RawMessage) (any, string, error) {
	switch method {
	case "workspace_get":
		if a.wsBridge == nil {
			return nil, workspace.ErrCodeUIUnavailable, errors.New("workspace bridge not initialized")
		}
		snap, err := a.wsBridge.Snapshot()
		if err != nil {
			var wsErr *workspace.Error
			if errors.As(err, &wsErr) {
				return nil, wsErr.Code, wsErr
			}
			return nil, workspace.ErrCodeUIUnavailable, err
		}
		return snap, "", nil

	case "workspace_command":
		if a.wsBridge == nil {
			return nil, workspace.ErrCodeUIUnavailable, errors.New("workspace bridge not initialized")
		}
		var cmd workspace.Command
		if err := json.Unmarshal(payload, &cmd); err != nil {
			return nil, "invalid_request", err
		}
		ack, err := a.wsBridge.Execute(ctx, cmd)
		if err != nil {
			var wsErr *workspace.Error
			if errors.As(err, &wsErr) {
				return nil, wsErr.Code, wsErr
			}
			return nil, "workspace_command_failed", err
		}
		return ack, "", nil
	}
	return nil, "unknown_method", errors.New("unknown workspace ipc method")
}

// workspaceSnapshotForWindow resolves targetWindowID (or active focused window) and fetches its snapshot.
func (a *App) workspaceSnapshotForWindow(ctx context.Context, targetWindowID, pinnedWindowID string) (workspace.Snapshot, string, error) {
	if a.ipc == nil {
		snap, err := a.GetWorkspaceState()
		if err != nil {
			var wsErr *workspace.Error
			if errors.As(err, &wsErr) {
				return workspace.Snapshot{}, wsErr.Code, wsErr
			}
			return workspace.Snapshot{}, workspace.ErrCodeUIUnavailable, err
		}
		return snap, "", nil
	}

	win, _, err := a.ipc.ResolveTargetWindow(targetWindowID, pinnedWindowID)
	if err != nil {
		return workspace.Snapshot{}, "window_unavailable", err
	}
	var snap workspace.Snapshot
	isSelf, code, ferr := a.ipc.ForwardToWindow(ctx, win.WindowID, "workspace_get", nil, &snap)
	if isSelf {
		res, c, lerr := a.handleIPCWorkspaceRPC(ctx, "workspace_get", nil)
		if lerr != nil {
			return workspace.Snapshot{}, c, lerr
		}
		return res.(workspace.Snapshot), "", nil
	}
	if ferr != nil {
		return workspace.Snapshot{}, code, ferr
	}
	return snap, "", nil
}

// executeWorkspaceCommandForWindow routes a workspace command to the specified or active target window.
func (a *App) executeWorkspaceCommandForWindow(ctx context.Context, targetWindowID, pinnedWindowID string, cmd workspace.Command) (workspace.CommandAck, string, error) {
	if a.ipc == nil {
		if a.wsBridge == nil {
			return workspace.CommandAck{}, workspace.ErrCodeUIUnavailable, errors.New("workspace bridge unavailable")
		}
		ack, err := a.wsBridge.Execute(ctx, cmd)
		if err != nil {
			var wsErr *workspace.Error
			if errors.As(err, &wsErr) {
				return workspace.CommandAck{}, wsErr.Code, wsErr
			}
			return workspace.CommandAck{}, "workspace_command_failed", err
		}
		return ack, "", nil
	}

	win, _, err := a.ipc.ResolveTargetWindow(targetWindowID, pinnedWindowID)
	if err != nil {
		return workspace.CommandAck{}, "window_unavailable", err
	}
	var ack workspace.CommandAck
	isSelf, code, ferr := a.ipc.ForwardToWindow(ctx, win.WindowID, "workspace_command", cmd, &ack)
	if isSelf {
		raw, _ := json.Marshal(cmd)
		res, c, lerr := a.handleIPCWorkspaceRPC(ctx, "workspace_command", raw)
		if lerr != nil {
			return workspace.CommandAck{}, c, lerr
		}
		return res.(workspace.CommandAck), "", nil
	}
	if ferr != nil {
		return workspace.CommandAck{}, code, ferr
	}
	return ack, "", nil
}

// ListWindows returns all live GUI windows registered on the IPC hub.
func (a *App) ListWindows() []ipc.WindowInfo {
	if a.ipc == nil {
		return nil
	}
	return a.ipc.ListWindows()
}

// handleCustomIPCRPC dispatches authenticated control RPCs received on this window's Unix socket.
func (a *App) handleCustomIPCRPC(ctx context.Context, method string, payload json.RawMessage, _ ipc.PeerIdentity) (any, string, error) {
	switch method {
	case "workspace_get", "workspace_command":
		return a.handleIPCWorkspaceRPC(ctx, method, payload)
	case "agent_call", "approval_prompt", "approval_resolve", "agent_kill":
		return a.handleIPCAgentRPC(ctx, method, payload)
	default:
		return nil, "unknown_method", errors.New("unknown custom ipc method: " + method)
	}
}
