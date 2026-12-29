package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"suox/internal/core/agent"
	"suox/internal/core/ipc"
	"suox/internal/core/store"
	syncdiff "suox/internal/core/sync"
	"suox/internal/core/transfer"
	"suox/internal/core/vfs"
	"suox/internal/core/workspace"
)

type stubAgentHost struct {
	db       *store.DB
	localFS  *vfs.LocalFS
	hub      *ipc.Hub
	wsBridge *workspace.Bridge
	onPrompt func(prompt agent.ApprovalPrompt)
}

func (h *stubAgentHost) DB() *store.DB { return h.db }
func (h *stubAgentHost) ResolveEndpoint(_ context.Context, _ string) (transfer.EndpointInfo, error) {
	return transfer.EndpointInfo{FS: h.localFS}, nil
}
func (h *stubAgentHost) IsSiteConnected(string) bool { return false }
func (h *stubAgentHost) ConnectSite(context.Context, string) (string, string, bool, error) {
	return "", "", true, nil
}
func (h *stubAgentHost) DisconnectSite(string) {}
func (h *stubAgentHost) ListWindows() []ipc.WindowInfo {
	if h.hub != nil {
		return h.hub.ListWindows()
	}
	return []ipc.WindowInfo{{WindowID: "win-1", IsOwner: true}}
}
func (h *stubAgentHost) ResolveTargetWindow(reqID, pinned string) (ipc.WindowInfo, error) {
	if h.hub != nil {
		w, _, err := h.hub.ResolveTargetWindow(reqID, pinned)
		return w, err
	}
	return ipc.WindowInfo{WindowID: "win-1", IsOwner: true}, nil
}
func (h *stubAgentHost) GetWorkspaceState(context.Context, string, string) (workspace.Snapshot, string, error) {
	snap, err := h.wsBridge.Snapshot()
	if err != nil {
		return workspace.Snapshot{}, agent.CodeUIUnavailable, err
	}
	return snap, "", nil
}
func (h *stubAgentHost) ExecuteWorkspaceCommand(ctx context.Context, _, _ string, cmd workspace.Command) (workspace.CommandAck, string, error) {
	ack, err := h.wsBridge.Execute(ctx, cmd)
	if err != nil {
		return workspace.CommandAck{}, agent.CodeConflict, err
	}
	return ack, "", nil
}
func (h *stubAgentHost) EnqueueTransfer(context.Context, transfer.EnqueueRequest) (store.TransferTask, error) {
	return store.TransferTask{ID: "task-1", State: store.StatePending}, nil
}
func (h *stubAgentHost) ListTasks() ([]store.TransferTask, error) { return nil, nil }
func (h *stubAgentHost) GetTask(id string) (store.TransferTask, []store.TransferItem, error) {
	return store.TransferTask{ID: id, State: store.StateDone}, nil, nil
}
func (h *stubAgentHost) PauseTask(string) error  { return nil }
func (h *stubAgentHost) ResumeTask(string) error { return nil }
func (h *stubAgentHost) CancelTask(string) error { return nil }
func (h *stubAgentHost) PredictTransferRoute(src, dst string) transfer.S2SRouteDecision {
	return transfer.S2SRouteDecision{RouteMode: store.RouteLocal, Reason: "local"}
}
func (h *stubAgentHost) CompareDirectories(ctx context.Context, req syncdiff.CompareRequest) (syncdiff.CompareSummary, error) {
	return syncdiff.CompareDirs(ctx, func(_ string) (transfer.EndpointInfo, error) {
		return transfer.EndpointInfo{FS: h.localFS}, nil
	}, req)
}
func (h *stubAgentHost) ExecuteSyncPlan(context.Context, string, string, string, string, syncdiff.SyncDirection, []syncdiff.DiffEntry) ([]store.TransferTask, error) {
	return nil, nil
}
func (h *stubAgentHost) CompressEntries(context.Context, string, string, []string, string, string) (string, error) {
	return "", nil
}
func (h *stubAgentHost) ExtractArchive(context.Context, string, string, bool) (string, error) {
	return "", nil
}
func (h *stubAgentHost) PresentApproval(_ context.Context, _ string, prompt agent.ApprovalPrompt) error {
	if h.onPrompt != nil {
		h.onPrompt(prompt)
	}
	return nil
}
func (h *stubAgentHost) OnActivityChanged(agent.ActivityStatus) {}

func runSession(t *testing.T, srv *Server, requests ...string) []rpcResponse {
	t.Helper()
	resps := make([]rpcResponse, 0, len(requests))
	for _, request := range requests {
		var in, out bytes.Buffer
		in.WriteString(request)
		in.WriteByte('\n')
		if err := srv.Serve(context.Background(), &in, &out); err != nil {
			t.Fatalf("Serve failed: %v", err)
		}
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if line == "" {
				continue
			}
			var response rpcResponse
			if err := json.Unmarshal([]byte(line), &response); err != nil {
				t.Fatalf("invalid json response %q: %v", line, err)
			}
			resps = append(resps, response)
		}
	}
	return resps
}

func TestMCPHandshakeCatalogAndNoOwnerGUIRequired(t *testing.T) {
	emptyAppDir := t.TempDir()
	srv := NewServer("0.2.0", DefaultOwnerInvoker(emptyAppDir))

	resps := runSession(t, srv,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"codex-cli","version":"1.0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_sites","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"ssh_exec","arguments":{"cmd":"id"}}}`,
	)

	// Notification produces no response -> 5 responses total.
	if len(resps) != 5 {
		t.Fatalf("expected 5 responses, got %d", len(resps))
	}

	// 1. initialize
	initRes, _ := resps[0].Result.(map[string]any)
	if initRes["protocolVersion"] != "2025-03-26" {
		t.Fatalf("unexpected protocolVersion: %v", initRes["protocolVersion"])
	}
	serverInfo, _ := initRes["serverInfo"].(map[string]any)
	if serverInfo["name"] != "suox" || serverInfo["version"] != "0.2.0" {
		t.Fatalf("unexpected serverInfo: %v", serverInfo)
	}

	// 2. ping
	if resps[1].Error != nil {
		t.Fatalf("ping returned error: %+v", resps[1].Error)
	}

	// 3. tools/list
	listRes, _ := resps[2].Result.(map[string]any)
	toolsRaw, _ := listRes["tools"].([]any)
	if len(toolsRaw) != len(ToolCatalog()) || len(toolsRaw) < 27 {
		t.Fatalf("unexpected tool count: %d", len(toolsRaw))
	}
	for _, raw := range toolsRaw {
		tm, _ := raw.(map[string]any)
		if tm["name"] == "ssh_exec" || tm["name"] == "trust_host_key" {
			t.Fatalf("forbidden tool exposed: %v", tm["name"])
		}
	}

	// 4. list_sites with no GUI owner -> structured gui_required error
	callResBytes, _ := json.Marshal(resps[3].Result)
	var callRes callToolResult
	if err := json.Unmarshal(callResBytes, &callRes); err != nil {
		t.Fatalf("unmarshal callToolResult: %v", err)
	}
	if !callRes.IsError || len(callRes.Content) != 1 {
		t.Fatalf("expected tool error for gui_required, got %+v", callRes)
	}
	if !strings.Contains(callRes.Content[0].Text, `"code":"gui_required"`) {
		t.Fatalf("expected gui_required code, got %s", callRes.Content[0].Text)
	}

	// 5. ssh_exec is rejected as unknown/unsupported tool
	sshResBytes, _ := json.Marshal(resps[4].Result)
	var sshRes callToolResult
	_ = json.Unmarshal(sshResBytes, &sshRes)
	if !sshRes.IsError || !strings.Contains(sshRes.Content[0].Text, `"code":"invalid_request"`) {
		t.Fatalf("expected invalid_request for ssh_exec, got %+v", sshRes)
	}
}

func TestMCPEndToEndOverIPCWithAgentPolicyWriteAndApproval(t *testing.T) {
	// Use short temp dir under /tmp so Unix domain sockets stay well below sun_path limit.
	tmpRoot, err := os.MkdirTemp("/tmp", "suox-mcp-e2e-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpRoot) })

	appDir := filepath.Join(tmpRoot, "cfg")
	workDir := filepath.Join(tmpRoot, "work")
	if err := os.MkdirAll(appDir, 0o700); err != nil {
		t.Fatalf("mkdir appDir: %v", err)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workDir: %v", err)
	}

	db, err := store.Open(filepath.Join(appDir, "suox.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	// Configure sites: one opted in, one not opted in.
	_, err = db.UpsertSite(store.Site{
		ID:         "site-optin",
		Name:       "GPU-A100",
		Host:       "10.0.0.10",
		Port:       22,
		Username:   "researcher",
		AuthType:   store.AuthKey,
		AgentOptIn: true,
	})
	if err != nil {
		t.Fatalf("save opt-in site: %v", err)
	}
	_, err = db.UpsertSite(store.Site{
		ID:         "site-hidden",
		Name:       "Prod-Secret",
		Host:       "10.0.0.99",
		Port:       22,
		Username:   "root",
		AuthType:   store.AuthPassword,
		AgentOptIn: false,
	})
	if err != nil {
		t.Fatalf("save hidden site: %v", err)
	}

	// Enable Agent with full_approval + local path allowlist restricted to workDir.
	_, err = db.SaveAgentSettings(store.AgentSettings{
		Enabled:    true,
		Tier:       store.AgentTierFullApproval,
		AllowLocal: true,
	})
	if err != nil {
		t.Fatalf("save agent settings: %v", err)
	}
	_, err = db.UpsertAgentPathRule(store.AgentPathRule{
		EndpointID: "local",
		PathPrefix: workDir,
		OpMask:     "rw",
		Enabled:    true,
	})
	if err != nil {
		t.Fatalf("upsert path rule: %v", err)
	}

	host := &stubAgentHost{
		db:       db,
		localFS:  vfs.NewLocalFS(),
		wsBridge: workspace.NewBridge("win-1", nil),
	}
	svc := agent.NewService(host)

	// Automatically approve interactive prompts once during overwrite test.
	host.onPrompt = func(prompt agent.ApprovalPrompt) {
		go func() {
			time.Sleep(15 * time.Millisecond)
			svc.ResolveApproval(prompt.ID, "approve_once")
		}()
	}

	hub, err := ipc.Start(appDir, ipc.Handlers{
		HandleCustomRPC: func(ctx context.Context, method string, payload json.RawMessage, _ ipc.PeerIdentity) (any, string, error) {
			if method == "agent_call" {
				var req agent.ToolCallRequest
				if err := json.Unmarshal(payload, &req); err != nil {
					return nil, agent.CodeInvalidRequest, err
				}
				return svc.Call(ctx, req), "", nil
			}
			return nil, "unknown_method", os.ErrInvalid
		},
	})
	if err != nil {
		t.Fatalf("start ipc hub: %v", err)
	}
	t.Cleanup(func() { _ = hub.Close() })
	host.hub = hub
	if !hub.IsOwner() {
		t.Fatalf("expected test hub to be control owner")
	}

	targetFile := filepath.Join(workDir, "notes.md")
	outsideFile := filepath.Join(tmpRoot, "outside.txt")

	srv := NewServer("0.2.0", DefaultOwnerInvoker(appDir))

	// Step 1: initialize, list_sites, create file, read file, attempt out-of-scope read.
	resps := runSession(t, srv,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","clientInfo":{"name":"claude-code","version":"2.0"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_sites","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"write_file","arguments":{"endpoint_id":"local","path":`+mustJSON(targetFile)+`,"content":"# Hello\n","expected_revision":"none"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read_file","arguments":{"endpoint_id":"local","path":`+mustJSON(targetFile)+`}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"read_file","arguments":{"endpoint_id":"local","path":`+mustJSON(outsideFile)+`}}}`,
	)
	if len(resps) != 5 {
		t.Fatalf("expected 5 responses, got %d", len(resps))
	}

	// Verify list_sites only includes opt-in site.
	sitesTool := decodeToolResult(t, resps[1])
	if sitesTool.IsError {
		t.Fatalf("list_sites failed: %s", sitesTool.Content[0].Text)
	}
	if !strings.Contains(sitesTool.Content[0].Text, "GPU-A100") || strings.Contains(sitesTool.Content[0].Text, "Prod-Secret") {
		t.Fatalf("list_sites opt-in filtering broken: %s", sitesTool.Content[0].Text)
	}

	// Verify write_file create succeeded and returned revision.
	createTool := decodeToolResult(t, resps[2])
	if createTool.IsError {
		t.Fatalf("write_file create failed: %s", createTool.Content[0].Text)
	}
	var createPayload struct {
		Revision string `json:"revision"`
	}
	if err := json.Unmarshal([]byte(createTool.Content[0].Text), &createPayload); err != nil || createPayload.Revision == "" {
		t.Fatalf("expected revision in write_file result, got %s", createTool.Content[0].Text)
	}

	// Verify read_file returned content and matching revision.
	readTool := decodeToolResult(t, resps[3])
	if readTool.IsError || !strings.Contains(readTool.Content[0].Text, "# Hello") {
		t.Fatalf("read_file unexpected result: %+v", readTool)
	}

	// Verify out-of-scope read was blocked by path allowlist.
	outsideTool := decodeToolResult(t, resps[4])
	if !outsideTool.IsError || !strings.Contains(outsideTool.Content[0].Text, `"code":"path_out_of_scope"`) {
		t.Fatalf("expected path_out_of_scope for outsideFile, got %+v", outsideTool)
	}

	// Step 2: Overwrite with matching revision (triggers interactive approval -> auto-approved),
	// then overwrite with stale revision (returns conflict), then compare_directories (snake_case),
	// then trigger Kill Switch -> agent_disabled.
	cmpDir := filepath.Join(workDir, "cmp")
	if err := os.MkdirAll(cmpDir, 0o755); err != nil {
		t.Fatalf("mkdir cmpDir: %v", err)
	}
	resps2 := runSession(t, srv,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"write_file","arguments":{"endpoint_id":"local","path":`+mustJSON(targetFile)+`,"content":"# Updated\n","expected_revision":`+mustJSON(createPayload.Revision)+`}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"write_file","arguments":{"endpoint_id":"local","path":`+mustJSON(targetFile)+`,"content":"# Stale\n","expected_revision":`+mustJSON(createPayload.Revision)+`}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"compare_directories","arguments":{"left_endpoint":"local","left_dir":`+mustJSON(workDir)+`,"right_endpoint":"local","right_dir":`+mustJSON(cmpDir)+`}}}`,
	)
	overwriteTool := decodeToolResult(t, resps2[0])
	if overwriteTool.IsError {
		t.Fatalf("approved overwrite failed: %s", overwriteTool.Content[0].Text)
	}
	raw, err := os.ReadFile(targetFile)
	if err != nil || string(raw) != "# Updated\n" {
		t.Fatalf("unexpected file content after overwrite: %q (%v)", string(raw), err)
	}

	staleTool := decodeToolResult(t, resps2[1])
	if !staleTool.IsError || !strings.Contains(staleTool.Content[0].Text, `"code":"conflict"`) {
		t.Fatalf("expected conflict on stale expected_revision, got %+v", staleTool)
	}

	cmpTool := decodeToolResult(t, resps2[2])
	if cmpTool.IsError || !strings.Contains(cmpTool.Content[0].Text, `"leftOnly":2`) || !strings.Contains(cmpTool.Content[0].Text, `"notes.md"`) {
		t.Fatalf("expected compare_directories leftOnly=2 including notes.md, got %+v", cmpTool)
	}

	// Trigger Kill Switch and verify subsequent MCP call fails with agent_disabled.
	if _, err := svc.TriggerKillSwitch(); err != nil {
		t.Fatalf("kill switch failed: %v", err)
	}
	resps3 := runSession(t, srv,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"list_sites","arguments":{}}}`,
	)
	afterKill := decodeToolResult(t, resps3[0])
	if !afterKill.IsError || !strings.Contains(afterKill.Content[0].Text, `"code":"agent_disabled"`) {
		t.Fatalf("expected agent_disabled after kill switch, got %+v", afterKill)
	}

	// Verify audit trail recorded the client name from MCP initialize.
	audits, err := db.ListAgentAudit(20)
	if err != nil || len(audits) < 5 {
		t.Fatalf("expected audit entries, got %d (%v)", len(audits), err)
	}
	foundClient := false
	for _, a := range audits {
		if a.ClientName == "claude-code/2.0" {
			foundClient = true
			break
		}
	}
	if !foundClient {
		t.Fatalf("expected audit log to record MCP clientName 'claude-code/2.0', got %+v", audits[0])
	}
}

func decodeToolResult(t *testing.T, resp rpcResponse) callToolResult {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected JSON-RPC protocol error: %+v", resp.Error)
	}
	b, _ := json.Marshal(resp.Result)
	var out callToolResult
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("decode callToolResult: %v", err)
	}
	return out
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestMCPProtocolStrictnessSchemaParityAndCancellation(t *testing.T) {
	// 1. Verify write_file description reflects agent.MaxWriteFileBytes and compress enum has all 5 formats.
	wantSize := fmt.Sprintf("%d MiB", agent.MaxWriteFileBytes/(1024*1024))
	foundWrite, foundCompress := false, false
	for _, td := range ToolCatalog() {
		if td.Name == "write_file" {
			foundWrite = true
			if !strings.Contains(td.Description, wantSize) {
				t.Fatalf("write_file description %q missing %q", td.Description, wantSize)
			}
		}
		if td.Name == "compress" {
			foundCompress = true
			props := td.InputSchema["properties"].(map[string]any)
			fmtProp := props["format"].(map[string]any)
			enumVals := fmtProp["enum"].([]string)
			if len(enumVals) != 5 {
				t.Fatalf("expected 5 compress formats, got %v", enumVals)
			}
		}
	}
	if !foundWrite || !foundCompress {
		t.Fatal("missing write_file or compress in catalog")
	}

	// 2. Strict JSON-RPC 2.0 validation: missing jsonrpc, object id, unknown tool arg, missing required arg.
	srv := NewServer("0.2.0", func(ctx context.Context, req agent.ToolCallRequest) agent.ToolCallResponse {
		return agent.ToolCallResponse{OK: true, Result: map[string]any{"ok": true}}
	})
	resps := runSession(t, srv,
		`{"id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":{"bad":true},"method":"ping"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_dir","arguments":{"path":"/tmp","unknown_arg":1}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_dir","arguments":{}}}`,
	)
	if len(resps) != 4 {
		t.Fatalf("expected 4 error responses, got %d", len(resps))
	}
	if resps[0].Error == nil || resps[0].Error.Code != -32600 {
		t.Fatalf("missing jsonrpc must return -32600, got %+v", resps[0])
	}
	if resps[1].Error == nil || resps[1].Error.Code != -32600 {
		t.Fatalf("object id must return -32600, got %+v", resps[1])
	}
	if resps[2].Error == nil || resps[2].Error.Code != -32602 {
		t.Fatalf("unknown arg must return -32602, got %+v", resps[2])
	}
	if resps[3].Error == nil || resps[3].Error.Code != -32602 {
		t.Fatalf("missing required arg must return -32602, got %+v", resps[3])
	}

	// 3. Concurrent dispatch & notifications/cancelled: ping succeeds while blocked tools/call is waiting,
	//    then notifications/cancelled unblocks the stuck tool call promptly.
	started := make(chan struct{})
	canceled := make(chan struct{})
	srv2 := NewServer("0.2.0", func(ctx context.Context, req agent.ToolCallRequest) agent.ToolCallResponse {
		close(started)
		<-ctx.Done()
		close(canceled)
		return agent.ToolCallResponse{OK: false, Error: agent.NewError(agent.CodeKilled, "canceled", false, nil)}
	})

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv2.Serve(context.Background(), inR, outW)
		_ = outW.Close()
	}()

	dec := json.NewDecoder(outR)
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"list_sites","arguments":{}}}`+"\n")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("tool call did not start")
	}

	// Ping MUST respond immediately without waiting behind blocked tools/call id=10.
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":11,"method":"ping"}`+"\n")
	var pingResp rpcResponse
	if err := dec.Decode(&pingResp); err != nil {
		t.Fatalf("decode ping response: %v", err)
	}
	if string(bytes.TrimSpace(pingResp.ID)) != "11" || pingResp.Error != nil {
		t.Fatalf("expected immediate ping response id=11, got %+v", pingResp)
	}

	// Send notifications/cancelled for id=10 and verify it cancels promptly.
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":10}}`+"\n")
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("notifications/cancelled did not cancel in-flight tool call")
	}

	var cancelResp rpcResponse
	if err := dec.Decode(&cancelResp); err != nil {
		t.Fatalf("decode canceled tool response: %v", err)
	}
	if string(bytes.TrimSpace(cancelResp.ID)) != "10" {
		t.Fatalf("expected canceled tool response id=10, got %+v", cancelResp)
	}
	_ = inW.Close()
	if err := <-serveDone; err != nil {
		t.Fatalf("Serve returned error: %v", err)
	}
}
