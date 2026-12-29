package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"suox/internal/core/agent"
	"suox/internal/core/ipc"
	"suox/internal/core/store"
	syncdiff "suox/internal/core/sync"
	"suox/internal/core/transfer"
	"suox/internal/core/workspace"
)

type appAgentHost struct {
	app *App
}

func (h *appAgentHost) DB() *store.DB { return h.app.db }

func (h *appAgentHost) ResolveEndpoint(ctx context.Context, endpointID string) (transfer.EndpointInfo, error) {
	ep, _, err := h.app.resolveEndpointAutoReconnect(ctx, endpointID)
	return ep, err
}

func (h *appAgentHost) IsSiteConnected(siteID string) bool {
	if h.app.pool == nil {
		return false
	}
	_, ok := h.app.pool.Get(siteID)
	return ok
}

func (h *appAgentHost) ConnectSite(_ context.Context, siteID string) (string, string, bool, error) {
	res := h.app.ConnectSite(siteID, "")
	if res.HostKeyPrompt != nil {
		return "", "", true, nil
	}
	if !res.Connected {
		if res.Error == "" {
			return "", "", false, errors.New("connection failed")
		}
		return "", "", false, errors.New(res.Error)
	}
	return res.EndpointID, res.InitialDir, false, nil
}

func (h *appAgentHost) DisconnectSite(siteID string) {
	h.app.DisconnectSite(siteID)
}

func (h *appAgentHost) ListWindows() []ipc.WindowInfo {
	return h.app.ListWindows()
}

func (h *appAgentHost) ResolveTargetWindow(requestedWindowID, pinnedWindowID string) (ipc.WindowInfo, error) {
	if h.app.ipc == nil {
		return ipc.WindowInfo{WindowID: "local-window", IsOwner: true}, nil
	}
	win, _, err := h.app.ipc.ResolveTargetWindow(requestedWindowID, pinnedWindowID)
	return win, err
}

func (h *appAgentHost) GetWorkspaceState(ctx context.Context, windowID, pinnedWindowID string) (workspace.Snapshot, string, error) {
	return h.app.workspaceSnapshotForWindow(ctx, windowID, pinnedWindowID)
}

func (h *appAgentHost) ExecuteWorkspaceCommand(ctx context.Context, windowID, pinnedWindowID string, cmd workspace.Command) (workspace.CommandAck, string, error) {
	return h.app.executeWorkspaceCommandForWindow(ctx, windowID, pinnedWindowID, cmd)
}

func (h *appAgentHost) EnqueueTransfer(_ context.Context, req transfer.EnqueueRequest) (store.TransferTask, error) {
	return h.app.EnqueueTransfer(req)
}

func (h *appAgentHost) ListTasks() ([]store.TransferTask, error) {
	return h.app.ListTasks()
}

func (h *appAgentHost) GetTask(taskID string) (store.TransferTask, []store.TransferItem, error) {
	if h.app.db == nil {
		return store.TransferTask{}, nil, errors.New("database not initialized")
	}
	t, err := h.app.db.GetTask(taskID)
	if err != nil {
		return store.TransferTask{}, nil, err
	}
	tasks := []store.TransferTask{t}
	h.app.decorateRunningTasks(tasks)
	items, _ := h.app.db.ListItemsByTask(taskID)
	return tasks[0], items, nil
}

func (h *appAgentHost) PauseTask(taskID string) error  { return h.app.PauseTask(taskID) }
func (h *appAgentHost) ResumeTask(taskID string) error { return h.app.ResumeTask(taskID) }
func (h *appAgentHost) CancelTask(taskID string) error { return h.app.CancelTask(taskID) }

func (h *appAgentHost) PredictTransferRoute(srcEndpoint, dstEndpoint string) transfer.S2SRouteDecision {
	return h.app.PredictTransferRoute(srcEndpoint, dstEndpoint)
}

func (h *appAgentHost) CompareDirectories(_ context.Context, req syncdiff.CompareRequest) (syncdiff.CompareSummary, error) {
	return h.app.CompareDirectories(req)
}

func (h *appAgentHost) ExecuteSyncPlan(_ context.Context, leftEp, leftDir, rightEp, rightDir string, dir syncdiff.SyncDirection, entries []syncdiff.DiffEntry) ([]store.TransferTask, error) {
	return h.app.ExecuteSyncPlan(leftEp, leftDir, rightEp, rightDir, dir, entries, true, transfer.ServerToServerPolicy{})
}

func (h *appAgentHost) CompressEntries(_ context.Context, endpointID, dirPath string, names []string, archiveName, format string) (string, error) {
	return h.app.CompressEntries(endpointID, dirPath, names, archiveName, format)
}

func (h *appAgentHost) ExtractArchive(_ context.Context, endpointID, archivePath string, intoSubdir bool) (string, error) {
	return h.app.ExtractArchive(endpointID, archivePath, intoSubdir)
}

func (h *appAgentHost) PresentApproval(ctx context.Context, targetWindowID string, prompt agent.ApprovalPrompt) error {
	if h.app.ipc == nil || targetWindowID == "" || targetWindowID == h.app.ipc.ID() {
		h.app.emitEvent("agent:approval", prompt)
		return nil
	}
	isSelf, _, err := h.app.ipc.ForwardToWindow(ctx, targetWindowID, "approval_prompt", prompt, nil)
	if isSelf {
		h.app.emitEvent("agent:approval", prompt)
		return nil
	}
	return err
}

func (h *appAgentHost) OnActivityChanged(status agent.ActivityStatus) {
	h.app.emitEvent("agent:status", status)
}

// --- Wails-bound Agent Settings, Audit, Approval & Kill Switch RPCs ---

func (a *App) GetAgentSettings() (store.AgentSettings, error) {
	if a.db == nil {
		return store.AgentSettings{}, errors.New("database not initialized")
	}
	return a.db.GetAgentSettings()
}

func (a *App) SaveAgentSettings(settings store.AgentSettings) (store.AgentSettings, error) {
	if a.db == nil {
		return store.AgentSettings{}, errors.New("database not initialized")
	}
	saved, err := a.db.SaveAgentSettings(settings)
	if err != nil {
		return store.AgentSettings{}, err
	}
	if !saved.Enabled && a.agentSvc != nil {
		a.agentSvc.Approvals().KillAll(saved.KillGeneration)
	}
	if a.agentSvc != nil {
		a.emitEvent("agent:status", a.agentSvc.Status())
	}
	return saved, nil
}

func (a *App) GetAgentStatus() agent.ActivityStatus {
	if a.agentSvc == nil {
		return agent.ActivityStatus{PendingApprovals: []agent.ApprovalPrompt{}}
	}
	return a.agentSvc.Status()
}

func (a *App) TriggerAgentKillSwitch() (store.AgentSettings, error) {
	if a.agentSvc == nil {
		if a.db == nil {
			return store.AgentSettings{}, errors.New("database not initialized")
		}
		return a.db.TriggerAgentKillSwitch()
	}
	// If this window is not the Control Owner, also notify Owner to cancel active calls/approvals.
	if a.ipc != nil && !a.ipc.IsOwner() && a.appDir != "" {
		var out store.AgentSettings
		if _, err := ipc.CallOwnerRPC(context.Background(), a.appDir, "agent_kill", nil, &out); err == nil {
			a.emitEvent("agent:status", a.agentSvc.Status())
			return out, nil
		}
	}
	return a.agentSvc.TriggerKillSwitch()
}

func (a *App) ListAgentPathRules(endpointID string) ([]store.AgentPathRule, error) {
	if a.db == nil {
		return nil, errors.New("database not initialized")
	}
	return a.db.ListAgentPathRules(endpointID)
}

func (a *App) SaveAgentPathRule(rule store.AgentPathRule) (store.AgentPathRule, error) {
	if a.db == nil {
		return store.AgentPathRule{}, errors.New("database not initialized")
	}
	return a.db.UpsertAgentPathRule(rule)
}

func (a *App) DeleteAgentPathRule(id string) error {
	if a.db == nil {
		return errors.New("database not initialized")
	}
	return a.db.DeleteAgentPathRule(id)
}

func (a *App) ListAgentAudit(limit int) ([]store.AgentAuditEntry, error) {
	if a.db == nil {
		return nil, errors.New("database not initialized")
	}
	return a.db.ListAgentAudit(limit)
}

type approvalResolvePayload struct {
	ApprovalID string `json:"approvalId"`
	Decision   string `json:"decision"`
}

func (a *App) ResolveAgentApproval(approvalID, decision string) error {
	if a.agentSvc != nil && a.agentSvc.ResolveApproval(approvalID, decision) {
		return nil
	}
	// If a non-owner GUI window displayed the forwarded prompt, forward resolution to Control Owner.
	if a.ipc != nil && !a.ipc.IsOwner() && a.appDir != "" {
		_, err := ipc.CallOwnerRPC(context.Background(), a.appDir, "approval_resolve", approvalResolvePayload{
			ApprovalID: approvalID,
			Decision:   decision,
		}, nil)
		return err
	}
	return nil
}

// GetMCPConfigSnippet returns a ready-to-paste MCP client configuration pointing
// to the current SuoX executable.
func (a *App) GetMCPConfigSnippet() string {
	exe := "suox"
	if p, err := os.Executable(); err == nil && strings.TrimSpace(p) != "" {
		exe = p
	}
	snippet := map[string]any{
		"mcpServers": map[string]any{
			"suox": map[string]any{
				"command": exe,
				"args":    []string{"mcp"},
			},
		},
	}
	b, err := json.MarshalIndent(snippet, "", "  ")
	if err != nil {
		return fmt.Sprintf(`{"mcpServers":{"suox":{"command":%q,"args":["mcp"]}}}`, exe)
	}
	return string(b)
}

func (a *App) handleIPCAgentRPC(ctx context.Context, method string, payload json.RawMessage) (any, string, error) {
	switch method {
	case "agent_call":
		if a.agentSvc == nil {
			return nil, agent.CodeInternalError, errors.New("agent service unavailable")
		}
		var req agent.ToolCallRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, agent.CodeInvalidRequest, err
		}
		resp := a.agentSvc.Call(ctx, req)
		return resp, "", nil

	case "approval_prompt":
		var prompt agent.ApprovalPrompt
		if err := json.Unmarshal(payload, &prompt); err != nil {
			return nil, agent.CodeInvalidRequest, err
		}
		a.emitEvent("agent:approval", prompt)
		return map[string]bool{"presented": true}, "", nil

	case "approval_resolve":
		var res approvalResolvePayload
		if err := json.Unmarshal(payload, &res); err != nil {
			return nil, agent.CodeInvalidRequest, err
		}
		if a.agentSvc != nil {
			a.agentSvc.ResolveApproval(res.ApprovalID, res.Decision)
		}
		return map[string]bool{"resolved": true}, "", nil

	case "agent_kill":
		if a.agentSvc == nil {
			return nil, agent.CodeInternalError, errors.New("agent service unavailable")
		}
		st, err := a.agentSvc.TriggerKillSwitch()
		if err != nil {
			return nil, agent.CodeInternalError, err
		}
		return st, "", nil
	}
	return nil, "unknown_method", errors.New("unknown agent ipc method")
}
