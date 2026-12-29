package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"suox/internal/core/ipc"
	"suox/internal/core/store"
	syncdiff "suox/internal/core/sync"
	"suox/internal/core/transfer"
	"suox/internal/core/vfs"
	"suox/internal/core/workspace"
)

const (
	DefaultListDirLimit = 200
	MaxListDirLimit     = 500
	DefaultReadMaxBytes = 128 * 1024
	DefaultReadCapBytes = 512 * 1024
	HardReadCapBytes    = 1024 * 1024
	MaxWaitSeconds      = 30
)

// ToolCallRequest is the normalized envelope sent over IPC from `suox mcp` to the Owner GUI.
type ToolCallRequest struct {
	ClientName string          `json:"clientName"`
	Tool       string          `json:"tool"`
	WindowID   string          `json:"windowId,omitempty"`
	Args       json.RawMessage `json:"args,omitempty"`
}

// ToolCallResponse carries either Result or structured Error back over IPC.
type ToolCallResponse struct {
	OK     bool   `json:"ok"`
	Result any    `json:"result,omitempty"`
	Error  *Error `json:"error,omitempty"`
}

// RedactedSite exposes safe site metadata to Agents (never secrets or key contents).
type RedactedSite struct {
	ID                string         `json:"id"`
	Name              string         `json:"name"`
	GroupName         string         `json:"groupName,omitempty"`
	Host              string         `json:"host"`
	Port              int            `json:"port"`
	Username          string         `json:"username"`
	AuthType          store.AuthType `json:"authType"`
	DefaultRemoteDir  string         `json:"defaultRemoteDir,omitempty"`
	AllowS2SEphemeral bool           `json:"allowS2SEphemeralKey"`
	Connected         bool           `json:"connected"`
}

// ActivityStatus is exposed to the GUI top bar so users always see live Agent state.
type ActivityStatus struct {
	Enabled          bool             `json:"enabled"`
	Tier             store.AgentTier  `json:"tier"`
	KillGeneration   int64            `json:"killGeneration"`
	ActiveCalls      int              `json:"activeCalls"`
	LastClient       string           `json:"lastClient,omitempty"`
	LastTool         string           `json:"lastTool,omitempty"`
	LastActivityUnix int64            `json:"lastActivityUnix,omitempty"`
	PendingApprovals []ApprovalPrompt `json:"pendingApprovals"`
}

// Host abstracts the SuoX App operations needed by the Agent Service so it is
// cleanly decoupled from Wails and fully testable.
type Host interface {
	DB() *store.DB
	ResolveEndpoint(ctx context.Context, endpointID string) (transfer.EndpointInfo, error)
	IsSiteConnected(siteID string) bool
	ConnectSite(ctx context.Context, siteID string) (endpointID, initialDir string, hostKeyUntrusted bool, err error)
	DisconnectSite(siteID string)
	ListWindows() []ipc.WindowInfo
	ResolveTargetWindow(requestedWindowID, pinnedWindowID string) (ipc.WindowInfo, error)
	GetWorkspaceState(ctx context.Context, windowID, pinnedWindowID string) (workspace.Snapshot, string, error)
	ExecuteWorkspaceCommand(ctx context.Context, windowID, pinnedWindowID string, cmd workspace.Command) (workspace.CommandAck, string, error)
	EnqueueTransfer(ctx context.Context, req transfer.EnqueueRequest) (store.TransferTask, error)
	ListTasks() ([]store.TransferTask, error)
	GetTask(taskID string) (store.TransferTask, []store.TransferItem, error)
	PauseTask(taskID string) error
	ResumeTask(taskID string) error
	CancelTask(taskID string) error
	PredictTransferRoute(srcEndpoint, dstEndpoint string) transfer.S2SRouteDecision
	CompareDirectories(ctx context.Context, req syncdiff.CompareRequest) (syncdiff.CompareSummary, error)
	ExecuteSyncPlan(ctx context.Context, leftEp, leftDir, rightEp, rightDir string, dir syncdiff.SyncDirection, entries []syncdiff.DiffEntry) ([]store.TransferTask, error)
	CompressEntries(ctx context.Context, endpointID, dirPath string, names []string, archiveName, format string) (string, error)
	ExtractArchive(ctx context.Context, endpointID, archivePath string, intoSubdir bool) (string, error)
	PresentApproval(ctx context.Context, targetWindowID string, prompt ApprovalPrompt) error
	OnActivityChanged(status ActivityStatus)
}

// Service validates, authorizes, audits, and executes Agent tool calls.
type Service struct {
	host      Host
	approvals *ApprovalManager

	mu               sync.Mutex
	activeCalls      int
	lastClient       string
	lastTool         string
	lastActivityUnix int64
	agentTasks       map[string]int64 // taskID -> killGeneration
	pathLocks        sync.Map         // endpoint/path -> *sync.Mutex
	genCtx           context.Context
	genCancel        context.CancelFunc
}

func NewService(host Host) *Service {
	genCtx, genCancel := context.WithCancel(context.Background())
	s := &Service{
		host:       host,
		agentTasks: make(map[string]int64),
		genCtx:     genCtx,
		genCancel:  genCancel,
	}
	s.approvals = NewApprovalManager(host.DB(), host.PresentApproval)
	return s
}

func (s *Service) CheckGeneration(expected int64) *Error {
	if s == nil || s.host == nil || s.host.DB() == nil {
		return nil
	}
	settings, err := s.host.DB().GetAgentSettings()
	if err != nil {
		return NewError(CodeInternalError, err.Error(), true, nil)
	}
	if settings.KillGeneration != expected {
		return NewError(CodeKilled, "Agent operation canceled by Kill Switch", false, nil)
	}
	return nil
}

func (s *Service) lockPath(endpoint, p string) func() {
	v, _ := s.pathLocks.LoadOrStore(endpoint+"\x00"+p, &sync.Mutex{})
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

func (s *Service) Approvals() *ApprovalManager {
	return s.approvals
}

func (s *Service) ResolveApproval(approvalID, decision string) bool {
	ok := s.approvals.Resolve(approvalID, decision)
	s.notifyActivity()
	return ok
}

func (s *Service) Status() ActivityStatus {
	var settings store.AgentSettings
	if db := s.host.DB(); db != nil {
		if st, err := db.GetAgentSettings(); err == nil {
			settings = st
		}
	}
	s.mu.Lock()
	st := ActivityStatus{
		Enabled:          settings.Enabled,
		Tier:             settings.Tier,
		KillGeneration:   settings.KillGeneration,
		ActiveCalls:      s.activeCalls,
		LastClient:       s.lastClient,
		LastTool:         s.lastTool,
		LastActivityUnix: s.lastActivityUnix,
		PendingApprovals: s.approvals.ListPending(),
	}
	s.mu.Unlock()
	if st.PendingApprovals == nil {
		st.PendingApprovals = []ApprovalPrompt{}
	}
	return st
}

func (s *Service) notifyActivity() {
	if s.host != nil {
		s.host.OnActivityChanged(s.Status())
	}
}

// TriggerKillSwitch atomically disables Agent access, rejects all pending
// approvals, clears session grants, and cancels every running Agent-owned task.
func (s *Service) TriggerKillSwitch() (store.AgentSettings, error) {
	db := s.host.DB()
	if db == nil {
		return store.AgentSettings{}, errors.New("database unavailable")
	}
	settings, err := db.TriggerAgentKillSwitch()
	if err != nil {
		return store.AgentSettings{}, err
	}
	s.mu.Lock()
	if s.genCancel != nil {
		s.genCancel()
	}
	s.genCtx, s.genCancel = context.WithCancel(context.Background())
	s.mu.Unlock()
	s.approvals.KillAll(settings.KillGeneration)

	s.mu.Lock()
	taskIDs := make([]string, 0, len(s.agentTasks))
	for id := range s.agentTasks {
		taskIDs = append(taskIDs, id)
	}
	s.agentTasks = make(map[string]int64)
	s.mu.Unlock()

	for _, id := range taskIDs {
		_ = s.host.CancelTask(id)
	}
	s.notifyActivity()
	return settings, nil
}

func (s *Service) trackAgentTask(taskID string, gen int64) {
	if taskID == "" {
		return
	}
	s.mu.Lock()
	s.agentTasks[taskID] = gen
	s.mu.Unlock()
}

func hashArgs(raw json.RawMessage) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// Call executes one Agent tool request with full policy, approval, and audit enforcement.
func (s *Service) Call(ctx context.Context, req ToolCallRequest) ToolCallResponse {
	start := time.Now()
	s.mu.Lock()
	genCtx := s.genCtx
	s.mu.Unlock()
	callCtx, cancelCall := context.WithCancel(ctx)
	defer cancelCall()
	if genCtx != nil {
		go func() {
			select {
			case <-genCtx.Done():
				cancelCall()
			case <-callCtx.Done():
			}
		}()
	}
	client := strings.TrimSpace(req.ClientName)
	if client == "" {
		client = "mcp-client"
	}

	s.mu.Lock()
	s.activeCalls++
	s.lastClient = client
	s.lastTool = req.Tool
	s.lastActivityUnix = start.Unix()
	s.mu.Unlock()
	s.notifyActivity()

	defer func() {
		s.mu.Lock()
		if s.activeCalls > 0 {
			s.activeCalls--
		}
		s.mu.Unlock()
		s.notifyActivity()
	}()

	var (
		auditEndpoint   string
		auditPath       string
		auditPolicy     = "allow"
		auditApprovalID string
	)

	res, aerr := s.dispatch(callCtx, client, req, &auditEndpoint, &auditPath, &auditPolicy, &auditApprovalID)

	if db := s.host.DB(); db != nil {
		outcome := "ok"
		errCode := ""
		if aerr != nil {
			outcome = "error"
			errCode = aerr.Code
		}
		_ = db.AppendAgentAudit(store.AgentAuditEntry{
			ClientName:   client,
			ToolName:     req.Tool,
			EndpointID:   auditEndpoint,
			PathSummary:  auditPath,
			ArgsHash:     hashArgs(req.Args),
			PolicyResult: auditPolicy,
			ApprovalID:   auditApprovalID,
			Outcome:      outcome,
			ErrorCode:    errCode,
			DurationMs:   time.Since(start).Milliseconds(),
		})
	}

	if aerr != nil {
		return ToolCallResponse{OK: false, Error: aerr}
	}
	return ToolCallResponse{OK: true, Result: res}
}

func (s *Service) loadSettingsAndSite(endpointID string) (store.AgentSettings, *store.Site, []store.AgentPathRule, *Error) {
	db := s.host.DB()
	if db == nil {
		return store.AgentSettings{}, nil, nil, NewError(CodeInternalError, "database not initialized", false, nil)
	}
	settings, err := db.GetAgentSettings()
	if err != nil {
		return store.AgentSettings{}, nil, nil, NewError(CodeInternalError, err.Error(), false, nil)
	}
	var site *store.Site
	if strings.HasPrefix(endpointID, "sftp:") {
		siteID := strings.TrimPrefix(endpointID, "sftp:")
		st, serr := db.GetSite(siteID)
		if serr != nil {
			return settings, nil, nil, NewError(CodeNotFound, fmt.Sprintf("site %q not found", siteID), false, nil)
		}
		site = &st
	}
	rules, _ := db.ListAgentPathRules(endpointID)
	return settings, site, rules, nil
}

func (s *Service) authorize(
	ctx context.Context,
	client, tool, windowID string,
	op OpClass,
	endpointID, pathSummary string,
	isCrossSite bool,
	details map[string]any,
	auditPolicy *string,
	auditApprovalID *string,
) (store.AgentSettings, *Error) {
	settings, site, _, lerr := s.loadSettingsAndSite(endpointID)
	if lerr != nil {
		*auditPolicy = "deny"
		return settings, lerr
	}
	dec, perr := EvaluateOperation(settings, op, endpointID, site, isCrossSite)
	*auditPolicy = dec.RuleResult
	if perr != nil {
		return settings, perr
	}
	if !dec.RequiresApproval {
		return settings, nil
	}

	win, werr := s.host.ResolveTargetWindow(windowID, settings.PinnedWindowID)
	if werr != nil {
		return settings, NewError(CodeWindowUnavailable, werr.Error(), false, nil)
	}

	s.notifyActivity()
	apprID, aerr := s.approvals.Request(ctx, settings.KillGeneration, ApprovalPrompt{
		Requester:      client,
		ToolName:       tool,
		TargetWindowID: win.WindowID,
		EndpointID:     endpointID,
		PathSummary:    pathSummary,
		RiskLevel:      dec.RiskLevel,
		OpClass:        op,
		Details:        details,
	})
	*auditApprovalID = apprID
	s.notifyActivity()
	if aerr != nil {
		return settings, aerr
	}
	if gerr := s.CheckGeneration(settings.KillGeneration); gerr != nil {
		return settings, gerr
	}
	return settings, nil
}

func decodeArgs(raw json.RawMessage, dst any) *Error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return NewError(CodeInvalidRequest, fmt.Sprintf("invalid arguments: %v", err), false, nil)
	}
	return nil
}

func (s *Service) dispatch(
	ctx context.Context,
	client string,
	req ToolCallRequest,
	auditEndpoint *string,
	auditPath *string,
	auditPolicy *string,
	auditApprovalID *string,
) (any, *Error) {
	switch req.Tool {
	case "list_windows":
		if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, "", "", false, nil, auditPolicy, auditApprovalID); err != nil {
			return nil, err
		}
		return map[string]any{"windows": s.host.ListWindows()}, nil

	case "get_workspace_state":
		settings, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, "", "", false, nil, auditPolicy, auditApprovalID)
		if err != nil {
			return nil, err
		}
		if gerr := s.CheckGeneration(settings.KillGeneration); gerr != nil {
			return nil, gerr
		}
		snap, code, werr := s.host.GetWorkspaceState(ctx, req.WindowID, settings.PinnedWindowID)
		if werr != nil {
			return nil, NewError(nonEmpty(code, CodeUIUnavailable), werr.Error(), false, nil)
		}
		return snap, nil

	case "navigate_pane", "open_tab", "close_tab", "select_paths", "open_live_view", "close_live_view", "focus_pane":
		var args struct {
			WindowID     string   `json:"window_id"`
			BaseRevision int64    `json:"base_revision"`
			Side         string   `json:"side"`
			TabID        string   `json:"tab_id"`
			EndpointID   string   `json:"endpoint_id"`
			SiteID       string   `json:"site_id"`
			Path         string   `json:"path"`
			Paths        []string `json:"paths"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		winID := nonEmpty(args.WindowID, req.WindowID)
		epID := args.EndpointID
		if epID == "" && args.SiteID != "" {
			epID = "sftp:" + args.SiteID
		}
		*auditEndpoint = epID
		*auditPath = args.Path

		settings, err := s.authorize(ctx, client, req.Tool, winID, OpUI, epID, args.Path, false, nil, auditPolicy, auditApprovalID)
		if err != nil {
			return nil, err
		}
		if epID != "" && args.Path != "" {
			ep, rerr := s.host.ResolveEndpoint(ctx, epID)
			if rerr == nil {
				_, _, rules, _ := s.loadSettingsAndSite(epID)
				if _, verr := ValidatePath(ctx, ep.FS, epID, args.Path, false, rules); verr != nil {
					return nil, verr
				}
			}
		}
		ack, code, cerr := s.host.ExecuteWorkspaceCommand(ctx, winID, settings.PinnedWindowID, workspace.Command{
			BaseRevision: args.BaseRevision,
			Action:       req.Tool,
			Side:         args.Side,
			TabID:        args.TabID,
			EndpointID:   epID,
			SiteID:       args.SiteID,
			Path:         args.Path,
			Paths:        args.Paths,
		})
		if cerr != nil {
			return nil, NewError(nonEmpty(code, CodeUIUnavailable), cerr.Error(), code == CodeConflict, nil)
		}
		return ack, nil

	case "list_sites":
		settings, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, "", "", false, nil, auditPolicy, auditApprovalID)
		if err != nil {
			return nil, err
		}
		sites, serr := s.host.DB().ListSites()
		if serr != nil {
			return nil, NewError(CodeInternalError, serr.Error(), false, nil)
		}
		out := make([]RedactedSite, 0, len(sites))
		for _, st := range sites {
			if !st.AgentOptIn {
				continue
			}
			out = append(out, RedactedSite{
				ID:                st.ID,
				Name:              st.Name,
				GroupName:         st.GroupName,
				Host:              st.Host,
				Port:              st.Port,
				Username:          st.Username,
				AuthType:          st.AuthType,
				DefaultRemoteDir:  st.DefaultRemoteDir,
				AllowS2SEphemeral: st.AllowS2SEphemeralKey,
				Connected:         s.host.IsSiteConnected(st.ID),
			})
		}
		return map[string]any{
			"allowLocal": settings.AllowLocal,
			"sites":      out,
		}, nil

	case "connect_site":
		var args struct {
			SiteID string `json:"site_id"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.SiteID) == "" {
			return nil, NewError(CodeInvalidRequest, "site_id is required", false, nil)
		}
		epID := "sftp:" + args.SiteID
		*auditEndpoint = epID
		if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, epID, "", false, nil, auditPolicy, auditApprovalID); err != nil {
			return nil, err
		}
		gotEp, initDir, untrusted, cerr := s.host.ConnectSite(ctx, args.SiteID)
		if untrusted {
			return nil, NewError(
				"host_key_untrusted",
				"SSH host key is untrusted or mismatched; user must manually verify and trust it in SuoX GUI",
				false,
				map[string]any{"siteId": args.SiteID},
			)
		}
		if cerr != nil {
			if strings.Contains(strings.ToLower(cerr.Error()), "vault") && strings.Contains(strings.ToLower(cerr.Error()), "lock") {
				return nil, NewError(CodeVaultLocked, cerr.Error(), false, nil)
			}
			return nil, NewError(CodeInternalError, cerr.Error(), true, nil)
		}
		return map[string]any{"connected": true, "endpointId": gotEp, "initialDir": initDir}, nil

	case "disconnect_site":
		var args struct {
			SiteID string `json:"site_id"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.SiteID) == "" {
			return nil, NewError(CodeInvalidRequest, "site_id is required", false, nil)
		}
		epID := "sftp:" + args.SiteID
		*auditEndpoint = epID
		settings, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpControl, epID, "", false, nil, auditPolicy, auditApprovalID)
		if err != nil {
			return nil, err
		}
		if gerr := s.CheckGeneration(settings.KillGeneration); gerr != nil {
			return nil, gerr
		}
		s.host.DisconnectSite(args.SiteID)
		return map[string]any{"disconnected": true, "siteId": args.SiteID}, nil

	case "list_dir":
		var args struct {
			EndpointID    string `json:"endpoint_id"`
			Path          string `json:"path"`
			Cursor        string `json:"cursor"`
			Limit         int    `json:"limit"`
			IncludeHidden bool   `json:"include_hidden"`
			Filter        string `json:"filter"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		epID := nonEmpty(args.EndpointID, "local")
		*auditEndpoint = epID
		*auditPath = args.Path
		if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, epID, args.Path, false, nil, auditPolicy, auditApprovalID); err != nil {
			return nil, err
		}
		ep, rerr := s.host.ResolveEndpoint(ctx, epID)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		_, _, rules, _ := s.loadSettingsAndSite(epID)
		cleanDir, verr := ValidatePath(ctx, ep.FS, epID, args.Path, false, rules)
		if verr != nil {
			return nil, verr
		}
		entries, lerr := ep.FS.List(ctx, cleanDir)
		if lerr != nil {
			return nil, NewError(CodeInternalError, lerr.Error(), true, nil)
		}
		filterQ := strings.ToLower(strings.TrimSpace(args.Filter))
		filtered := make([]vfs.Entry, 0, len(entries))
		for _, e := range entries {
			if !args.IncludeHidden && strings.HasPrefix(e.Name, ".") {
				continue
			}
			if filterQ != "" && !strings.Contains(strings.ToLower(e.Name), filterQ) {
				continue
			}
			filtered = append(filtered, e)
		}
		sort.Slice(filtered, func(i, j int) bool {
			if filtered[i].IsDir != filtered[j].IsDir {
				return filtered[i].IsDir
			}
			return filtered[i].Name < filtered[j].Name
		})
		limit := args.Limit
		if limit <= 0 {
			limit = DefaultListDirLimit
		}
		if limit > MaxListDirLimit {
			limit = MaxListDirLimit
		}
		offset := 0
		if args.Cursor != "" {
			if parsed, perr := strconv.Atoi(args.Cursor); perr == nil && parsed >= 0 {
				offset = parsed
			}
		}
		if offset > len(filtered) {
			offset = len(filtered)
		}
		end := offset + limit
		nextCursor := ""
		if end < len(filtered) {
			nextCursor = strconv.Itoa(end)
		} else {
			end = len(filtered)
		}
		return map[string]any{
			"endpointId": epID,
			"path":       cleanDir,
			"total":      len(filtered),
			"entries":    filtered[offset:end],
			"nextCursor": nextCursor,
		}, nil

	case "stat":
		var args struct {
			EndpointID string `json:"endpoint_id"`
			Path       string `json:"path"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		epID := nonEmpty(args.EndpointID, "local")
		*auditEndpoint = epID
		*auditPath = args.Path
		if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, epID, args.Path, false, nil, auditPolicy, auditApprovalID); err != nil {
			return nil, err
		}
		ep, rerr := s.host.ResolveEndpoint(ctx, epID)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		_, _, rules, _ := s.loadSettingsAndSite(epID)
		cleanPath, verr := ValidatePath(ctx, ep.FS, epID, args.Path, false, rules)
		if verr != nil {
			return nil, verr
		}
		st, serr := ep.FS.Stat(ctx, cleanPath)
		if serr != nil {
			if errors.Is(serr, vfs.ErrNotFound) {
				return nil, NewError(CodeNotFound, serr.Error(), false, map[string]any{"path": cleanPath})
			}
			return nil, NewError(CodeInternalError, serr.Error(), true, nil)
		}
		rev := ""
		if !st.IsDir && !st.IsSymlink && st.Size <= MaxWriteFileBytes {
			if r, exists, cerr := ComputeFileRevision(ctx, ep.FS, cleanPath); cerr == nil && exists {
				rev = r
			}
		}
		return map[string]any{
			"endpointId": epID,
			"entry":      st,
			"revision":   rev,
		}, nil

	case "read_file":
		var args struct {
			EndpointID string `json:"endpoint_id"`
			Path       string `json:"path"`
			Mode       string `json:"mode"` // "document" (default) or "tail"
			Offset     int64  `json:"offset"`
			MaxBytes   int64  `json:"max_bytes"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		epID := nonEmpty(args.EndpointID, "local")
		*auditEndpoint = epID
		*auditPath = args.Path
		if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, epID, args.Path, false, nil, auditPolicy, auditApprovalID); err != nil {
			return nil, err
		}
		ep, rerr := s.host.ResolveEndpoint(ctx, epID)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		_, _, rules, _ := s.loadSettingsAndSite(epID)
		cleanPath, verr := ValidatePath(ctx, ep.FS, epID, args.Path, false, rules)
		if verr != nil {
			return nil, verr
		}
		st, serr := ep.FS.Stat(ctx, cleanPath)
		if serr != nil {
			if errors.Is(serr, vfs.ErrNotFound) {
				return nil, NewError(CodeNotFound, serr.Error(), false, nil)
			}
			return nil, NewError(CodeInternalError, serr.Error(), true, nil)
		}
		if st.IsDir {
			return nil, NewError(CodeInvalidRequest, "cannot read directory as file", false, nil)
		}
		maxBytes := args.MaxBytes
		if maxBytes <= 0 {
			maxBytes = DefaultReadMaxBytes
		}
		if maxBytes > HardReadCapBytes {
			maxBytes = HardReadCapBytes
		}
		mode := strings.ToLower(strings.TrimSpace(args.Mode))
		if mode == "" {
			mode = "document"
		}
		startOffset := args.Offset
		if mode == "tail" {
			if startOffset < 0 || startOffset == 0 && st.Size > maxBytes {
				startOffset = st.Size - maxBytes
				if startOffset < 0 {
					startOffset = 0
				}
			}
		} else if startOffset < 0 {
			startOffset = 0
		}
		if startOffset > st.Size {
			startOffset = st.Size
		}
		rc, oerr := ep.FS.OpenRead(ctx, cleanPath, startOffset)
		if oerr != nil {
			return nil, NewError(CodeInternalError, oerr.Error(), true, nil)
		}
		raw, rerr := io.ReadAll(io.LimitReader(rc, maxBytes))
		_ = rc.Close()
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
			return map[string]any{
				"endpointId": epID,
				"path":       cleanPath,
				"size":       st.Size,
				"binary":     true,
				"content":    "",
			}, nil
		}
		nextOffset := startOffset + int64(len(raw))
		hasMore := nextOffset < st.Size
		rev := ""
		if startOffset == 0 && !hasMore {
			sum := sha256.Sum256(raw)
			rev = fmt.Sprintf("%d:%d:%s", st.Size, st.ModTimeUnix, hex.EncodeToString(sum[:]))
		}
		return map[string]any{
			"endpointId": epID,
			"path":       cleanPath,
			"mode":       mode,
			"offset":     startOffset,
			"nextOffset": nextOffset,
			"size":       st.Size,
			"hasMore":    hasMore,
			"binary":     false,
			"revision":   rev,
			"content":    string(raw),
		}, nil

	case "write_file":
		var args struct {
			EndpointID       string `json:"endpoint_id"`
			Path             string `json:"path"`
			Content          string `json:"content"`
			ContentBase64    string `json:"content_base64"`
			ExpectedRevision string `json:"expected_revision"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		epID := nonEmpty(args.EndpointID, "local")
		*auditEndpoint = epID
		*auditPath = args.Path
		var data []byte
		if args.ContentBase64 != "" {
			decoded, derr := base64.StdEncoding.DecodeString(args.ContentBase64)
			if derr != nil {
				return nil, NewError(CodeInvalidRequest, fmt.Sprintf("invalid content_base64: %v", derr), false, nil)
			}
			data = decoded
		} else {
			data = []byte(args.Content)
		}
		isOverwrite := strings.TrimSpace(args.ExpectedRevision) != "" && strings.TrimSpace(args.ExpectedRevision) != "none"
		opClass := OpWrite
		if isOverwrite {
			opClass = OpDestructive
		}
		settings, err := s.authorize(ctx, client, req.Tool, req.WindowID, opClass, epID, args.Path, false, map[string]any{
			"endpointId": epID,
			"path":       args.Path,
			"bytes":      len(data),
			"overwrite":  isOverwrite,
		}, auditPolicy, auditApprovalID)
		if err != nil {
			return nil, err
		}
		ep, rerr := s.host.ResolveEndpoint(ctx, epID)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		_, _, rules, _ := s.loadSettingsAndSite(epID)
		cleanPath, verr := ValidatePath(ctx, ep.FS, epID, args.Path, true, rules)
		if verr != nil {
			return nil, verr
		}
		if gerr := s.CheckGeneration(settings.KillGeneration); gerr != nil {
			return nil, gerr
		}
		unlock := s.lockPath(epID, cleanPath)
		defer unlock()
		if _, verr := ValidatePath(ctx, ep.FS, epID, cleanPath, true, rules); verr != nil {
			return nil, verr
		}
		if gerr := s.CheckGeneration(settings.KillGeneration); gerr != nil {
			return nil, gerr
		}
		res, werr := AtomicWriteFile(ctx, ep.FS, cleanPath, data, args.ExpectedRevision)
		if werr != nil {
			var ae *Error
			if errors.As(werr, &ae) {
				return nil, ae
			}
			return nil, NewError(CodeInternalError, werr.Error(), false, nil)
		}
		return res, nil

	case "mkdir":
		var args struct {
			EndpointID string `json:"endpoint_id"`
			Path       string `json:"path"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		epID := nonEmpty(args.EndpointID, "local")
		*auditEndpoint = epID
		*auditPath = args.Path
		settings, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpWrite, epID, args.Path, false, nil, auditPolicy, auditApprovalID)
		if err != nil {
			return nil, err
		}
		ep, rerr := s.host.ResolveEndpoint(ctx, epID)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		_, _, rules, _ := s.loadSettingsAndSite(epID)
		cleanPath, verr := ValidatePath(ctx, ep.FS, epID, args.Path, true, rules)
		if verr != nil {
			return nil, verr
		}
		if gerr := s.CheckGeneration(settings.KillGeneration); gerr != nil {
			return nil, gerr
		}
		unlock := s.lockPath(epID, cleanPath)
		defer unlock()
		if _, verr := ValidatePath(ctx, ep.FS, epID, cleanPath, true, rules); verr != nil {
			return nil, verr
		}
		var merr error
		if ep.FS.Kind() == vfs.EndpointLocal {
			merr = mkdirNoFollow(cleanPath)
		} else {
			merr = ep.FS.MkdirAll(ctx, cleanPath)
		}
		if merr != nil {
			return nil, NewError(CodeInternalError, merr.Error(), false, nil)
		}
		return map[string]any{"created": true, "endpointId": epID, "path": cleanPath}, nil

	case "rename":
		var args struct {
			EndpointID string `json:"endpoint_id"`
			OldPath    string `json:"old_path"`
			NewPath    string `json:"new_path"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		epID := nonEmpty(args.EndpointID, "local")
		*auditEndpoint = epID
		*auditPath = args.OldPath + " -> " + args.NewPath
		settings, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpWrite, epID, *auditPath, false, nil, auditPolicy, auditApprovalID)
		if err != nil {
			return nil, err
		}
		ep, rerr := s.host.ResolveEndpoint(ctx, epID)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		_, _, rules, _ := s.loadSettingsAndSite(epID)
		cleanOld, verr := ValidatePath(ctx, ep.FS, epID, args.OldPath, true, rules)
		if verr != nil {
			return nil, verr
		}
		cleanNew, verr := ValidatePath(ctx, ep.FS, epID, args.NewPath, true, rules)
		if verr != nil {
			return nil, verr
		}
		if gerr := s.CheckGeneration(settings.KillGeneration); gerr != nil {
			return nil, gerr
		}
		unlock := s.lockPath(epID, cleanOld+"\x00"+cleanNew)
		defer unlock()
		if _, verr := ValidatePath(ctx, ep.FS, epID, cleanOld, true, rules); verr != nil {
			return nil, verr
		}
		if _, verr := ValidatePath(ctx, ep.FS, epID, cleanNew, true, rules); verr != nil {
			return nil, verr
		}
		var renameErr error
		if ep.FS.Kind() == vfs.EndpointLocal {
			renameErr = renameNoReplaceNoFollow(cleanOld, cleanNew)
		} else {
			renameErr = ep.FS.RenameNoReplace(ctx, cleanOld, cleanNew)
		}
		if renameErr != nil {
			if errors.Is(renameErr, vfs.ErrAlreadyExists) {
				return nil, NewError(CodeConflict, "destination path already exists", false, nil)
			}
			return nil, NewError(CodeInternalError, renameErr.Error(), false, nil)
		}
		return map[string]any{"renamed": true, "oldPath": cleanOld, "newPath": cleanNew}, nil

	case "remove":
		var args struct {
			EndpointID string `json:"endpoint_id"`
			Path       string `json:"path"`
			Recursive  bool   `json:"recursive"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		epID := nonEmpty(args.EndpointID, "local")
		*auditEndpoint = epID
		*auditPath = args.Path
		settings, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpDestructive, epID, args.Path, false, map[string]any{
			"endpointId": epID,
			"path":       args.Path,
			"recursive":  args.Recursive,
		}, auditPolicy, auditApprovalID)
		if err != nil {
			return nil, err
		}
		ep, rerr := s.host.ResolveEndpoint(ctx, epID)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		_, _, rules, _ := s.loadSettingsAndSite(epID)
		cleanPath, verr := ValidatePath(ctx, ep.FS, epID, args.Path, true, rules)
		if verr != nil {
			return nil, verr
		}
		if cleanPath == "/" {
			return nil, NewError(CodePathOutOfScope, "refusing to remove root directory '/'", false, nil)
		}
		if gerr := s.CheckGeneration(settings.KillGeneration); gerr != nil {
			return nil, gerr
		}
		unlock := s.lockPath(epID, cleanPath)
		defer unlock()
		if _, verr := ValidatePath(ctx, ep.FS, epID, cleanPath, true, rules); verr != nil {
			return nil, verr
		}
		var derr error
		if ep.FS.Kind() == vfs.EndpointLocal {
			derr = removeNoFollow(cleanPath, args.Recursive)
		} else {
			derr = ep.FS.Remove(ctx, cleanPath, args.Recursive)
		}
		if derr != nil && !errors.Is(derr, vfs.ErrNotFound) {
			return nil, NewError(CodeInternalError, derr.Error(), false, nil)
		}
		return map[string]any{"removed": true, "endpointId": epID, "path": cleanPath}, nil

	case "predict_transfer_route":
		var args struct {
			SrcEndpoint string `json:"src_endpoint"`
			DstEndpoint string `json:"dst_endpoint"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		srcEp := nonEmpty(args.SrcEndpoint, "local")
		dstEp := nonEmpty(args.DstEndpoint, "local")
		*auditEndpoint = srcEp + " -> " + dstEp
		if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, srcEp, "", false, nil, auditPolicy, auditApprovalID); err != nil {
			return nil, err
		}
		if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, dstEp, "", false, nil, auditPolicy, auditApprovalID); err != nil {
			return nil, err
		}
		return s.host.PredictTransferRoute(srcEp, dstEp), nil

	case "transfer_files":
		var args struct {
			Kind             store.TaskKind       `json:"kind"` // copy | move
			SrcEndpoint      string               `json:"src_endpoint"`
			SrcPaths         []string             `json:"src_paths"`
			DstEndpoint      string               `json:"dst_endpoint"`
			DstDir           string               `json:"dst_dir"`
			ConflictPolicy   store.ConflictPolicy `json:"conflict_policy"`
			SnapshotDownload bool                 `json:"snapshot_download"`
			DryRun           bool                 `json:"dry_run"`
			WaitSeconds      int                  `json:"wait_seconds"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		if args.Kind == "" {
			args.Kind = store.TaskCopy
		}
		if args.Kind != store.TaskCopy && args.Kind != store.TaskMove {
			return nil, NewError(CodeInvalidRequest, "kind must be 'copy' or 'move'", false, nil)
		}
		if len(args.SrcPaths) == 0 || strings.TrimSpace(args.DstDir) == "" {
			return nil, NewError(CodeInvalidRequest, "src_paths and dst_dir are required", false, nil)
		}
		srcEp := nonEmpty(args.SrcEndpoint, "local")
		dstEp := nonEmpty(args.DstEndpoint, "local")
		*auditEndpoint = srcEp + " -> " + dstEp
		*auditPath = strings.Join(args.SrcPaths, ", ") + " -> " + args.DstDir

		opClass := OpTransfer
		if args.Kind == store.TaskMove || args.ConflictPolicy == store.ConflictOverwrite {
			opClass = OpDestructive
		}
		isCrossSite := srcEp != dstEp
		route := s.host.PredictTransferRoute(srcEp, dstEp)

		if args.DryRun {
			if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, srcEp, args.SrcPaths[0], false, nil, auditPolicy, auditApprovalID); err != nil {
				return nil, err
			}
			if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, dstEp, args.DstDir, false, nil, auditPolicy, auditApprovalID); err != nil {
				return nil, err
			}
			return map[string]any{
				"dryRun":      true,
				"kind":        args.Kind,
				"srcEndpoint": srcEp,
				"dstEndpoint": dstEp,
				"srcPaths":    args.SrcPaths,
				"dstDir":      args.DstDir,
				"route":       route,
			}, nil
		}

		// Verify source & destination authorization.
		settings, err := s.authorize(ctx, client, req.Tool, req.WindowID, opClass, srcEp, *auditPath, isCrossSite, map[string]any{
			"kind":        args.Kind,
			"srcEndpoint": srcEp,
			"dstEndpoint": dstEp,
			"srcPaths":    args.SrcPaths,
			"dstDir":      args.DstDir,
			"routeMode":   route.RouteMode,
		}, auditPolicy, auditApprovalID)
		if err != nil {
			return nil, err
		}
		// Also validate destination site opt-in.
		if _, dstSite, _, lerr := s.loadSettingsAndSite(dstEp); lerr != nil {
			return nil, lerr
		} else if _, perr := EvaluateOperation(settings, opClass, dstEp, dstSite, isCrossSite); perr != nil {
			return nil, perr
		}

		srcResolved, rerr := s.host.ResolveEndpoint(ctx, srcEp)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		dstResolved, rerr := s.host.ResolveEndpoint(ctx, dstEp)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		_, _, srcRules, _ := s.loadSettingsAndSite(srcEp)
		_, _, dstRules, _ := s.loadSettingsAndSite(dstEp)

		cleanDstDir, verr := ValidatePath(ctx, dstResolved.FS, dstEp, args.DstDir, true, dstRules)
		if verr != nil {
			return nil, verr
		}
		cleanSrcs := make([]string, 0, len(args.SrcPaths))
		for _, p := range args.SrcPaths {
			cp, svErr := ValidatePath(ctx, srcResolved.FS, srcEp, p, args.Kind == store.TaskMove, srcRules)
			if svErr != nil {
				return nil, svErr
			}
			cleanSrcs = append(cleanSrcs, cp)
		}

		policy := args.ConflictPolicy
		if policy == "" {
			policy = store.ConflictResume
		}
		tasks := make([]store.TransferTask, 0, len(cleanSrcs))
		for _, sp := range cleanSrcs {
			if gerr := s.CheckGeneration(settings.KillGeneration); gerr != nil {
				return nil, gerr
			}
			t, eerr := s.host.EnqueueTransfer(ctx, transfer.EnqueueRequest{
				Kind:             args.Kind,
				SrcEndpoint:      srcEp,
				DstEndpoint:      dstEp,
				SrcPath:          sp,
				DstDir:           cleanDstDir,
				ConflictPolicy:   policy,
				SnapshotDownload: args.SnapshotDownload,
			})
			if eerr != nil {
				return nil, NewError(CodeInternalError, eerr.Error(), true, nil)
			}
			s.trackAgentTask(t.ID, settings.KillGeneration)
			tasks = append(tasks, t)
		}

		if args.WaitSeconds > 0 && len(tasks) == 1 {
			finalTask, _ := s.waitForTask(ctx, tasks[0].ID, clampWaitSeconds(args.WaitSeconds))
			tasks[0] = finalTask
		}
		return map[string]any{
			"route": route,
			"tasks": tasks,
		}, nil

	case "compress":
		var args struct {
			EndpointID  string   `json:"endpoint_id"`
			DirPath     string   `json:"dir_path"`
			Names       []string `json:"names"`
			ArchiveName string   `json:"archive_name"`
			Format      string   `json:"format"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		epID := nonEmpty(args.EndpointID, "local")
		*auditEndpoint = epID
		*auditPath = path.Join(args.DirPath, args.ArchiveName)
		settings, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpWrite, epID, *auditPath, false, nil, auditPolicy, auditApprovalID)
		if err != nil {
			return nil, err
		}
		if gerr := s.CheckGeneration(settings.KillGeneration); gerr != nil {
			return nil, gerr
		}
		ep, rerr := s.host.ResolveEndpoint(ctx, epID)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		_, _, rules, _ := s.loadSettingsAndSite(epID)
		cleanDir, verr := ValidatePath(ctx, ep.FS, epID, args.DirPath, true, rules)
		if verr != nil {
			return nil, verr
		}
		outPath, cerr := s.host.CompressEntries(ctx, epID, cleanDir, args.Names, args.ArchiveName, args.Format)
		if cerr != nil {
			return nil, NewError(CodeInternalError, cerr.Error(), false, nil)
		}
		return map[string]any{"archivePath": outPath}, nil

	case "extract":
		var args struct {
			EndpointID  string `json:"endpoint_id"`
			ArchivePath string `json:"archive_path"`
			IntoSubdir  bool   `json:"into_subdir"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		epID := nonEmpty(args.EndpointID, "local")
		*auditEndpoint = epID
		*auditPath = args.ArchivePath
		settings, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpWrite, epID, args.ArchivePath, false, nil, auditPolicy, auditApprovalID)
		if err != nil {
			return nil, err
		}
		if gerr := s.CheckGeneration(settings.KillGeneration); gerr != nil {
			return nil, gerr
		}
		ep, rerr := s.host.ResolveEndpoint(ctx, epID)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		_, _, rules, _ := s.loadSettingsAndSite(epID)
		cleanArchive, verr := ValidatePath(ctx, ep.FS, epID, args.ArchivePath, true, rules)
		if verr != nil {
			return nil, verr
		}
		dst, eerr := s.host.ExtractArchive(ctx, epID, cleanArchive, args.IntoSubdir)
		if eerr != nil {
			return nil, NewError(CodeInternalError, eerr.Error(), false, nil)
		}
		return map[string]any{"extractedTo": dst}, nil

	case "compare_directories":
		var rawArgs struct {
			LeftEndpoint  string `json:"left_endpoint"`
			LeftDir       string `json:"left_dir"`
			RightEndpoint string `json:"right_endpoint"`
			RightDir      string `json:"right_dir"`
			Recursive     bool   `json:"recursive"`
			IncludeHidden bool   `json:"include_hidden"`
			CompareHash   bool   `json:"compare_hash"`
			// CamelCase aliases for backwards compatibility with syncdiff.CompareRequest
			LeftEndpointC  string `json:"leftEndpoint"`
			LeftDirC       string `json:"leftDir"`
			RightEndpointC string `json:"rightEndpoint"`
			RightDirC      string `json:"rightDir"`
			IncludeHiddenC bool   `json:"includeHidden"`
			CompareHashC   bool   `json:"compareHash"`
		}
		if err := decodeArgs(req.Args, &rawArgs); err != nil {
			return nil, err
		}
		args := syncdiff.CompareRequest{
			LeftEndpoint:  nonEmpty(nonEmpty(rawArgs.LeftEndpoint, rawArgs.LeftEndpointC), "local"),
			LeftDir:       nonEmpty(rawArgs.LeftDir, rawArgs.LeftDirC),
			RightEndpoint: nonEmpty(nonEmpty(rawArgs.RightEndpoint, rawArgs.RightEndpointC), "local"),
			RightDir:      nonEmpty(rawArgs.RightDir, rawArgs.RightDirC),
			Recursive:     rawArgs.Recursive,
			IncludeHidden: rawArgs.IncludeHidden || rawArgs.IncludeHiddenC,
			CompareHash:   rawArgs.CompareHash || rawArgs.CompareHashC,
		}
		*auditEndpoint = args.LeftEndpoint + " <-> " + args.RightEndpoint
		*auditPath = args.LeftDir + " <-> " + args.RightDir
		if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, args.LeftEndpoint, args.LeftDir, false, nil, auditPolicy, auditApprovalID); err != nil {
			return nil, err
		}
		if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, args.RightEndpoint, args.RightDir, false, nil, auditPolicy, auditApprovalID); err != nil {
			return nil, err
		}
		leftEp, rerr := s.host.ResolveEndpoint(ctx, args.LeftEndpoint)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		rightEp, rerr := s.host.ResolveEndpoint(ctx, args.RightEndpoint)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		_, _, leftRules, _ := s.loadSettingsAndSite(args.LeftEndpoint)
		_, _, rightRules, _ := s.loadSettingsAndSite(args.RightEndpoint)
		cleanLeft, verr := ValidatePath(ctx, leftEp.FS, args.LeftEndpoint, args.LeftDir, false, leftRules)
		if verr != nil {
			return nil, verr
		}
		cleanRight, verr := ValidatePath(ctx, rightEp.FS, args.RightEndpoint, args.RightDir, false, rightRules)
		if verr != nil {
			return nil, verr
		}
		args.LeftDir = cleanLeft
		args.RightDir = cleanRight
		sum, cerr := s.host.CompareDirectories(ctx, args)
		if cerr != nil {
			return nil, NewError(CodeInternalError, cerr.Error(), true, nil)
		}
		return sum, nil

	case "execute_sync_plan":
		var args struct {
			LeftEndpoint  string                 `json:"left_endpoint"`
			LeftDir       string                 `json:"left_dir"`
			RightEndpoint string                 `json:"right_endpoint"`
			RightDir      string                 `json:"right_dir"`
			Direction     syncdiff.SyncDirection `json:"direction"`
			Entries       []syncdiff.DiffEntry   `json:"entries"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		args.LeftEndpoint = nonEmpty(args.LeftEndpoint, "local")
		args.RightEndpoint = nonEmpty(args.RightEndpoint, "local")
		*auditEndpoint = args.LeftEndpoint + " <-> " + args.RightEndpoint
		*auditPath = args.LeftDir + " <-> " + args.RightDir

		settings, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpDestructive, args.LeftEndpoint, *auditPath, true, map[string]any{
			"direction": args.Direction,
			"count":     len(args.Entries),
			"left":      args.LeftEndpoint + ":" + args.LeftDir,
			"right":     args.RightEndpoint + ":" + args.RightDir,
		}, auditPolicy, auditApprovalID)
		if err != nil {
			return nil, err
		}
		if gerr := s.CheckGeneration(settings.KillGeneration); gerr != nil {
			return nil, gerr
		}
		if _, rSite, _, lerr := s.loadSettingsAndSite(args.RightEndpoint); lerr != nil {
			return nil, lerr
		} else if _, perr := EvaluateOperation(settings, OpDestructive, args.RightEndpoint, rSite, true); perr != nil {
			return nil, perr
		}
		leftEp, rerr := s.host.ResolveEndpoint(ctx, args.LeftEndpoint)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		rightEp, rerr := s.host.ResolveEndpoint(ctx, args.RightEndpoint)
		if rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		_, _, leftRules, _ := s.loadSettingsAndSite(args.LeftEndpoint)
		_, _, rightRules, _ := s.loadSettingsAndSite(args.RightEndpoint)
		cleanLeft, verr := ValidatePath(ctx, leftEp.FS, args.LeftEndpoint, args.LeftDir, true, leftRules)
		if verr != nil {
			return nil, verr
		}
		cleanRight, verr := ValidatePath(ctx, rightEp.FS, args.RightEndpoint, args.RightDir, true, rightRules)
		if verr != nil {
			return nil, verr
		}
		for i := range args.Entries {
			entry := &args.Entries[i]
			relRaw := strings.ReplaceAll(entry.RelPath, "\\", "/")
			if strings.TrimSpace(relRaw) == "" || strings.ContainsRune(relRaw, 0) || strings.HasPrefix(relRaw, "/") || hasRawTraversal(relRaw) {
				return nil, NewError(CodePathOutOfScope, "sync entry contains forbidden relative path", false, map[string]any{"relPath": entry.RelPath})
			}
			rel := path.Clean(relRaw)
			if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || rel != relRaw {
				return nil, NewError(CodePathOutOfScope, "sync entry contains forbidden relative path", false, map[string]any{"relPath": entry.RelPath})
			}
			derivedLeft := path.Join(cleanLeft, rel)
			derivedRight := path.Join(cleanRight, rel)
			if !pathWithinPrefix(derivedLeft, cleanLeft) || !pathWithinPrefix(derivedRight, cleanRight) {
				return nil, NewError(CodePathOutOfScope, "sync entry is outside comparison roots", false, map[string]any{"relPath": entry.RelPath})
			}
			if entry.LeftPath != "" && path.Clean(strings.ReplaceAll(entry.LeftPath, "\\", "/")) != derivedLeft ||
				entry.RightPath != "" && path.Clean(strings.ReplaceAll(entry.RightPath, "\\", "/")) != derivedRight {
				return nil, NewError(CodePathOutOfScope, "sync entry path does not match its relative path", false, map[string]any{"relPath": entry.RelPath})
			}
			if _, verr := ValidatePath(ctx, leftEp.FS, args.LeftEndpoint, derivedLeft, true, leftRules); verr != nil {
				return nil, verr
			}
			if _, verr := ValidatePath(ctx, rightEp.FS, args.RightEndpoint, derivedRight, true, rightRules); verr != nil {
				return nil, verr
			}
			entry.LeftPath, entry.RightPath = derivedLeft, derivedRight
		}
		tasks, serr := s.host.ExecuteSyncPlan(ctx, args.LeftEndpoint, cleanLeft, args.RightEndpoint, cleanRight, args.Direction, args.Entries)
		if serr != nil {
			return nil, NewError(CodeInternalError, serr.Error(), true, nil)
		}
		for _, t := range tasks {
			s.trackAgentTask(t.ID, settings.KillGeneration)
		}
		return map[string]any{"tasks": tasks}, nil

	case "list_tasks":
		if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, "", "", false, nil, auditPolicy, auditApprovalID); err != nil {
			return nil, err
		}
		tasks, terr := s.host.ListTasks()
		if terr != nil {
			return nil, NewError(CodeInternalError, terr.Error(), true, nil)
		}
		return map[string]any{"tasks": tasks}, nil

	case "get_task":
		var args struct {
			TaskID string `json:"task_id"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, "", args.TaskID, false, nil, auditPolicy, auditApprovalID); err != nil {
			return nil, err
		}
		task, items, terr := s.host.GetTask(args.TaskID)
		if terr != nil {
			return nil, NewError(CodeNotFound, terr.Error(), false, nil)
		}
		return map[string]any{"task": task, "items": items}, nil

	case "wait_task":
		var args struct {
			TaskID      string `json:"task_id"`
			WaitSeconds int    `json:"wait_seconds"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpRead, "", args.TaskID, false, nil, auditPolicy, auditApprovalID); err != nil {
			return nil, err
		}
		task, terr := s.waitForTask(ctx, args.TaskID, clampWaitSeconds(args.WaitSeconds))
		if terr != nil {
			return nil, NewError(CodeNotFound, terr.Error(), false, nil)
		}
		return map[string]any{"task": task, "terminal": task.State.IsTerminal()}, nil

	case "pause_task":
		var args struct {
			TaskID string `json:"task_id"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		_, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpTransfer, "", args.TaskID, false, nil, auditPolicy, auditApprovalID)
		if err != nil {
			return nil, err
		}
		if perr := s.host.PauseTask(args.TaskID); perr != nil {
			return nil, NewError(CodeInternalError, perr.Error(), true, nil)
		}
		return map[string]any{"paused": true, "taskId": args.TaskID}, nil

	case "resume_task":
		var args struct {
			TaskID string `json:"task_id"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		if _, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpTransfer, "", args.TaskID, false, nil, auditPolicy, auditApprovalID); err != nil {
			return nil, err
		}
		if rerr := s.host.ResumeTask(args.TaskID); rerr != nil {
			return nil, NewError(CodeInternalError, rerr.Error(), true, nil)
		}
		return map[string]any{"resumed": true, "taskId": args.TaskID}, nil

	case "cancel_task":
		var args struct {
			TaskID string `json:"task_id"`
		}
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		settings, err := s.authorize(ctx, client, req.Tool, req.WindowID, OpControl, "", args.TaskID, false, nil, auditPolicy, auditApprovalID)
		if err != nil {
			return nil, err
		}
		if gerr := s.CheckGeneration(settings.KillGeneration); gerr != nil {
			return nil, gerr
		}
		if cerr := s.host.CancelTask(args.TaskID); cerr != nil {
			return nil, NewError(CodeInternalError, cerr.Error(), true, nil)
		}
		return map[string]any{"canceled": true, "taskId": args.TaskID}, nil

	default:
		*auditPolicy = "deny"
		return nil, NewError(CodeInvalidRequest, fmt.Sprintf("unknown or unsupported tool %q", req.Tool), false, nil)
	}
}

func (s *Service) waitForTask(ctx context.Context, taskID string, waitSec int) (store.TransferTask, error) {
	deadline := time.Now().Add(time.Duration(waitSec) * time.Second)
	for {
		task, _, err := s.host.GetTask(taskID)
		if err != nil {
			return store.TransferTask{}, err
		}
		if task.State.IsTerminal() || task.State == store.StatePaused || task.State == store.StateFailed {
			return task, nil
		}
		if time.Now().After(deadline) {
			return task, nil
		}
		select {
		case <-time.After(250 * time.Millisecond):
		case <-ctx.Done():
			return task, nil
		}
	}
}

func clampWaitSeconds(v int) int {
	if v <= 0 {
		return 10
	}
	if v > MaxWaitSeconds {
		return MaxWaitSeconds
	}
	return v
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
