package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"suox/internal/core/ipc"
	"suox/internal/core/store"
	syncdiff "suox/internal/core/sync"
	"suox/internal/core/transfer"
	"suox/internal/core/vfs"
	"suox/internal/core/workspace"
)

type fakeHost struct {
	db              *store.DB
	localFS         *vfs.LocalFS
	remoteFS        vfs.FileSystem
	presentApproval func(ctx context.Context, targetWindowID string, prompt ApprovalPrompt) error
	canceledTasks   []string
	enqueueCount    int
	syncExecCount   int
}

func (f *fakeHost) DB() *store.DB { return f.db }
func (f *fakeHost) ResolveEndpoint(_ context.Context, endpointID string) (transfer.EndpointInfo, error) {
	if endpointID == "local" || endpointID == "" {
		return transfer.EndpointInfo{FS: f.localFS}, nil
	}
	if f.remoteFS != nil {
		return transfer.EndpointInfo{FS: f.remoteFS}, nil
	}
	return transfer.EndpointInfo{}, errors.New("not connected")
}
func (f *fakeHost) IsSiteConnected(string) bool { return false }
func (f *fakeHost) ConnectSite(context.Context, string) (string, string, bool, error) {
	return "", "", false, errors.New("unused")
}
func (f *fakeHost) DisconnectSite(string) {}
func (f *fakeHost) ListWindows() []ipc.WindowInfo {
	return []ipc.WindowInfo{{WindowID: "win-1", IsOwner: true, FocusOrder: 1}}
}
func (f *fakeHost) ResolveTargetWindow(req, _ string) (ipc.WindowInfo, error) {
	if req != "" && req != "win-1" {
		return ipc.WindowInfo{}, errors.New("missing window")
	}
	return ipc.WindowInfo{WindowID: "win-1", IsOwner: true, FocusOrder: 1}, nil
}
func (f *fakeHost) GetWorkspaceState(context.Context, string, string) (workspace.Snapshot, string, error) {
	return workspace.Snapshot{Revision: 1, WindowID: "win-1", ActiveSide: "left"}, "", nil
}
func (f *fakeHost) ExecuteWorkspaceCommand(context.Context, string, string, workspace.Command) (workspace.CommandAck, string, error) {
	return workspace.CommandAck{OK: true, Revision: 2}, "", nil
}
func (f *fakeHost) EnqueueTransfer(context.Context, transfer.EnqueueRequest) (store.TransferTask, error) {
	f.enqueueCount++
	return store.TransferTask{ID: "task-1", State: store.StatePending}, nil
}
func (f *fakeHost) ListTasks() ([]store.TransferTask, error) { return nil, nil }
func (f *fakeHost) GetTask(id string) (store.TransferTask, []store.TransferItem, error) {
	return store.TransferTask{ID: id, State: store.StateDone}, nil, nil
}
func (f *fakeHost) PauseTask(string) error  { return nil }
func (f *fakeHost) ResumeTask(string) error { return nil }
func (f *fakeHost) CancelTask(id string) error {
	f.canceledTasks = append(f.canceledTasks, id)
	return nil
}
func (f *fakeHost) PredictTransferRoute(string, string) transfer.S2SRouteDecision {
	return transfer.S2SRouteDecision{RouteMode: store.RouteLocal}
}
func (f *fakeHost) CompareDirectories(context.Context, syncdiff.CompareRequest) (syncdiff.CompareSummary, error) {
	return syncdiff.CompareSummary{}, nil
}
func (f *fakeHost) ExecuteSyncPlan(context.Context, string, string, string, string, syncdiff.SyncDirection, []syncdiff.DiffEntry) ([]store.TransferTask, error) {
	f.syncExecCount++
	return nil, nil
}
func (f *fakeHost) CompressEntries(context.Context, string, string, []string, string, string) (string, error) {
	return "", nil
}
func (f *fakeHost) ExtractArchive(context.Context, string, string, bool) (string, error) {
	return "", nil
}
func (f *fakeHost) PresentApproval(ctx context.Context, win string, prompt ApprovalPrompt) error {
	if f.presentApproval != nil {
		return f.presentApproval(ctx, win, prompt)
	}
	return nil
}
func (f *fakeHost) OnActivityChanged(ActivityStatus) {}

// noAtomicReplaceFS wraps LocalFS to simulate an SFTP server lacking posix-rename@openssh.com.
type noAtomicReplaceFS struct {
	*vfs.LocalFS
}

func (n *noAtomicReplaceFS) Kind() vfs.EndpointKind { return vfs.EndpointSFTP }
func (n *noAtomicReplaceFS) AtomicReplace(context.Context, string, string) error {
	return vfs.ErrUnsupported
}

func TestPathAllowlistAndSymlinkEscapeDefense(t *testing.T) {
	base := t.TempDir()
	allowed := filepath.Join(base, "allowed")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(allowed, "escape")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}

	fs := vfs.NewLocalFS()
	rules := []store.AgentPathRule{
		{ID: "r1", EndpointID: "local", PathPrefix: allowed, OpMask: "rw", Enabled: true},
	}

	// Normal path inside allowed succeeds.
	okPath, err := ValidatePath(context.Background(), fs, "local", filepath.Join(allowed, "report.md"), true, rules)
	if err != nil || okPath != filepath.Join(allowed, "report.md") {
		t.Fatalf("expected allowed path to pass, got %q err=%v", okPath, err)
	}

	// Traversal rejected.
	if _, err := ValidatePath(context.Background(), fs, "local", allowed+"/../outside/secret.txt", false, rules); err == nil || err.Code != CodePathOutOfScope {
		t.Fatalf("expected traversal to fail with path_out_of_scope, got %v", err)
	}

	// Symlink escape on read rejected by allowlist.
	if _, err := ValidatePath(context.Background(), fs, "local", filepath.Join(escapeLink, "secret.txt"), false, rules); err == nil || err.Code != CodePathOutOfScope {
		t.Fatalf("expected symlink escape read to fail with path_out_of_scope, got %v", err)
	}

	// Symlink ancestor on write rejected explicitly with symlink_denied.
	if _, err := ValidatePath(context.Background(), fs, "local", filepath.Join(escapeLink, "pwn.txt"), true, rules); err == nil || err.Code != CodeSymlinkDenied {
		t.Fatalf("expected symlink write to fail with symlink_denied, got %v", err)
	}

	// Sensitive .ssh path always blocked even without rules.
	if _, err := ValidatePath(context.Background(), fs, "local", filepath.Join(t.TempDir(), ".ssh", "id_ed25519"), false, nil); err == nil || err.Code != CodePathOutOfScope {
		t.Fatalf("expected .ssh path to be blocked, got %v", err)
	}
}

func TestAtomicWriteFileOptimisticConcurrencyAndUnsupportedAtomicReplace(t *testing.T) {
	dir := t.TempDir()
	fs := vfs.NewLocalFS()
	target := filepath.Join(dir, "notes.md")

	// Create-only succeeds when absent.
	res1, err := AtomicWriteFile(context.Background(), fs, target, []byte("v1\n"), "none")
	if err != nil || !res1.Created || res1.Revision == "" {
		t.Fatalf("expected create-only write to succeed: %+v err=%v", res1, err)
	}

	// Duplicate create-only returns conflict.
	if _, err := AtomicWriteFile(context.Background(), fs, target, []byte("v2\n"), "none"); err == nil {
		t.Fatal("expected duplicate create-only to fail with conflict")
	}

	// Stale revision fails with conflict.
	if _, err := AtomicWriteFile(context.Background(), fs, target, []byte("v2\n"), "1:1:deadbeef"); err == nil {
		t.Fatal("expected stale revision to fail with conflict")
	}

	// Matching revision overwrites atomically.
	res2, err := AtomicWriteFile(context.Background(), fs, target, []byte("v2-updated\n"), res1.Revision)
	if err != nil || res2.Created || res2.Revision == res1.Revision {
		t.Fatalf("expected atomic overwrite to succeed: %+v err=%v", res2, err)
	}

	// SFTP server lacking AtomicReplace preserves original file and returns atomic_replace_unsupported.
	fakeRemote := &noAtomicReplaceFS{LocalFS: fs}
	_, err = AtomicWriteFile(context.Background(), fakeRemote, target, []byte("v3-should-not-replace\n"), res2.Revision)
	var ae *Error
	if !errors.As(err, &ae) || ae.Code != CodeAtomicReplaceUnsupported {
		t.Fatalf("expected atomic_replace_unsupported, got %v", err)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "v2-updated\n" {
		t.Fatalf("original file must remain untouched on ErrUnsupported, got %q", string(got))
	}
}

func TestServicePolicyApprovalsKillSwitchAndAudit(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "suox.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	workDir := t.TempDir()
	victim := filepath.Join(workDir, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	host := &fakeHost{db: db, localFS: vfs.NewLocalFS()}
	svc := NewService(host)
	svc.Approvals().SetTimeout(2 * time.Second)

	// 1. Disabled by default.
	resp := svc.Call(context.Background(), ToolCallRequest{
		ClientName: "codex",
		Tool:       "list_dir",
		Args:       json.RawMessage(`{"endpoint_id":"local","path":"` + workDir + `"}`),
	})
	if resp.OK || resp.Error == nil || resp.Error.Code != CodeAgentDisabled {
		t.Fatalf("expected agent_disabled by default, got %+v", resp)
	}

	// 2. Enable full_approval and test approval deny -> file stays intact.
	_, _ = db.SaveAgentSettings(store.AgentSettings{
		Enabled:    true,
		Tier:       store.AgentTierFullApproval,
		AllowLocal: true,
	})
	host.presentApproval = func(_ context.Context, _ string, prompt ApprovalPrompt) error {
		go func() {
			time.Sleep(15 * time.Millisecond)
			svc.ResolveApproval(prompt.ID, DecisionDeny)
		}()
		return nil
	}
	denyResp := svc.Call(context.Background(), ToolCallRequest{
		ClientName: "codex",
		Tool:       "remove",
		Args:       json.RawMessage(`{"endpoint_id":"local","path":"` + victim + `","recursive":false}`),
	})
	if denyResp.OK || denyResp.Error == nil || denyResp.Error.Code != CodeApprovalDenied {
		t.Fatalf("expected approval_denied, got %+v", denyResp)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("denied remove must not delete file: %v", err)
	}

	// 3. Kill Switch cancels pending approval and disables Agent atomically.
	promptStarted := make(chan struct{})
	host.presentApproval = func(_ context.Context, _ string, _ ApprovalPrompt) error {
		close(promptStarted)
		return nil
	}
	done := make(chan ToolCallResponse, 1)
	go func() {
		done <- svc.Call(context.Background(), ToolCallRequest{
			ClientName: "codex",
			Tool:       "remove",
			Args:       json.RawMessage(`{"endpoint_id":"local","path":"` + victim + `","recursive":false}`),
		})
	}()
	<-promptStarted
	if _, err := svc.TriggerKillSwitch(); err != nil {
		t.Fatalf("TriggerKillSwitch: %v", err)
	}
	killResp := <-done
	if killResp.OK || killResp.Error == nil || killResp.Error.Code != CodeKilled {
		t.Fatalf("expected killed error after kill switch, got %+v", killResp)
	}

	// Verify audit trail recorded all calls.
	audit, err := db.ListAgentAudit(10)
	if err != nil || len(audit) < 3 {
		t.Fatalf("expected >=3 audit log entries, got %d err=%v", len(audit), err)
	}
}

func TestEvaluateOperationCapabilityMatrix(t *testing.T) {
	ops := []OpClass{OpRead, OpUI, OpTransfer, OpWrite, OpDestructive, OpControl}
	for _, tier := range []store.AgentTier{store.AgentTierReadOnly, store.AgentTierReadTransfer, store.AgentTierFullApproval} {
		for _, op := range ops {
			settings := store.AgentSettings{Enabled: true, Tier: tier, AllowLocal: true}
			dec, err := EvaluateOperation(settings, op, "", nil, false)
			allowed := false
			approval := false
			switch tier {
			case store.AgentTierReadOnly:
				allowed = op == OpRead
			case store.AgentTierReadTransfer:
				allowed = op == OpRead || op == OpUI || op == OpTransfer
			case store.AgentTierFullApproval:
				allowed = op == OpRead || op == OpUI || op == OpWrite || op == OpDestructive || op == OpControl
				approval = op == OpWrite || op == OpDestructive || op == OpControl
				if op == OpTransfer {
					allowed = true
				}
			}
			if allowed != (err == nil && dec.Allowed) || approval != dec.RequiresApproval {
				t.Errorf("tier=%s op=%s decision=%+v err=%v", tier, op, dec, err)
			}
		}
	}
}

func TestServiceTierEnforcementForgedSyncAndApprovalScoping(t *testing.T) {
	tmp := t.TempDir()
	db, err := store.Open(filepath.Join(tmp, "suox.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	workLeft := filepath.Join(tmp, "left")
	workRight := filepath.Join(tmp, "right")
	outside := filepath.Join(tmp, "outside")
	for _, d := range []string{workLeft, workRight, outside} {
		_ = os.MkdirAll(d, 0o755)
	}
	_ = os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600)

	_, _ = db.UpsertSite(store.Site{
		ID: "s1", Name: "S1", Host: "10.0.0.1", Port: 22, Username: "u", AuthType: store.AuthKey, AgentOptIn: true,
	})
	_, _ = db.UpsertAgentPathRule(store.AgentPathRule{EndpointID: "local", PathPrefix: workLeft, OpMask: "rw", Enabled: true})
	_, _ = db.UpsertAgentPathRule(store.AgentPathRule{EndpointID: "local", PathPrefix: workRight, OpMask: "rw", Enabled: true})

	// 1. read_transfer MUST reject write_file, mkdir, rename, compress, extract, cancel_task, disconnect_site.
	_, _ = db.SaveAgentSettings(store.AgentSettings{Enabled: true, Tier: store.AgentTierReadTransfer, AllowLocal: true})
	host := &fakeHost{db: db, localFS: vfs.NewLocalFS()}
	svc := NewService(host)

	deniedCases := []struct {
		tool string
		args map[string]any
	}{
		{"write_file", map[string]any{"endpoint_id": "local", "path": filepath.Join(workLeft, "a.txt"), "content": "hi", "expected_revision": "none"}},
		{"mkdir", map[string]any{"endpoint_id": "local", "path": filepath.Join(workLeft, "sub")}},
		{"rename", map[string]any{"endpoint_id": "local", "old_path": filepath.Join(workLeft, "a"), "new_path": filepath.Join(workLeft, "b")}},
		{"compress", map[string]any{"endpoint_id": "local", "dir_path": workLeft, "names": []string{"a"}, "archive_name": "a.zip", "format": "zip"}},
		{"extract", map[string]any{"endpoint_id": "local", "archive_path": filepath.Join(workLeft, "a.zip")}},
		{"cancel_task", map[string]any{"task_id": "task-1"}},
		{"disconnect_site", map[string]any{"site_id": "s1"}},
	}
	for _, tc := range deniedCases {
		raw, _ := json.Marshal(tc.args)
		resp := svc.Call(context.Background(), ToolCallRequest{ClientName: "test", Tool: tc.tool, Args: raw})
		if resp.OK || resp.Error == nil || resp.Error.Code != CodeTierDenied {
			t.Fatalf("read_transfer must deny %s with tier_denied, got %+v", tc.tool, resp)
		}
	}

	// 2. full_approval MUST prompt for create-only write_file, mkdir, rename, cancel_task, disconnect_site.
	_, _ = db.SaveAgentSettings(store.AgentSettings{Enabled: true, Tier: store.AgentTierFullApproval, AllowLocal: true})
	var promptedTools []string
	var pmu sync.Mutex
	host.presentApproval = func(_ context.Context, _ string, prompt ApprovalPrompt) error {
		pmu.Lock()
		promptedTools = append(promptedTools, prompt.ToolName)
		pmu.Unlock()
		go svc.ResolveApproval(prompt.ID, "approve_once")
		return nil
	}

	mustPrompt := []struct {
		tool string
		args map[string]any
	}{
		{"write_file", map[string]any{"endpoint_id": "local", "path": filepath.Join(workLeft, "new.txt"), "content": "ok", "expected_revision": "none"}},
		{"mkdir", map[string]any{"endpoint_id": "local", "path": filepath.Join(workLeft, "dir1")}},
		{"rename", map[string]any{"endpoint_id": "local", "old_path": filepath.Join(workLeft, "new.txt"), "new_path": filepath.Join(workLeft, "new2.txt")}},
		{"cancel_task", map[string]any{"task_id": "task-1"}},
		{"disconnect_site", map[string]any{"site_id": "s1"}},
	}
	for _, tc := range mustPrompt {
		raw, _ := json.Marshal(tc.args)
		resp := svc.Call(context.Background(), ToolCallRequest{ClientName: "test", Tool: tc.tool, Args: raw})
		if !resp.OK {
			t.Fatalf("expected approved %s to succeed, got %+v", tc.tool, resp)
		}
	}
	if len(promptedTools) != len(mustPrompt) {
		t.Fatalf("expected %d approval prompts, got %v", len(mustPrompt), promptedTools)
	}

	// 3. Forged execute_sync_plan entry with LeftPath outside root MUST fail with path_out_of_scope.
	forgedArgs, _ := json.Marshal(map[string]any{
		"left_endpoint":  "local",
		"left_dir":       workLeft,
		"right_endpoint": "local",
		"right_dir":      workRight,
		"direction":      "left_to_right",
		"entries": []map[string]any{
			{
				"relPath":         "ok.txt",
				"leftPath":        filepath.Join(outside, "secret.txt"),
				"rightPath":       filepath.Join(workRight, "ok.txt"),
				"status":          "left_only",
				"suggestedAction": "copy_l2r",
			},
		},
	})
	forgedResp := svc.Call(context.Background(), ToolCallRequest{ClientName: "test", Tool: "execute_sync_plan", Args: forgedArgs})
	if forgedResp.OK || forgedResp.Error == nil || forgedResp.Error.Code != CodePathOutOfScope {
		t.Fatalf("expected path_out_of_scope for forged sync entry, got %+v", forgedResp)
	}
	if host.syncExecCount != 0 || host.enqueueCount != 0 {
		t.Fatalf("forged sync entry must never execute sync or enqueue transfers")
	}

	// 4. Session approval grant for path A MUST still prompt for path B.
	var sessionPrompts int
	host.presentApproval = func(_ context.Context, _ string, prompt ApprovalPrompt) error {
		sessionPrompts++
		go svc.ResolveApproval(prompt.ID, "approve_session")
		return nil
	}
	wA, _ := json.Marshal(map[string]any{"endpoint_id": "local", "path": filepath.Join(workLeft, "a.md"), "content": "a", "expected_revision": "none"})
	wB, _ := json.Marshal(map[string]any{"endpoint_id": "local", "path": filepath.Join(workLeft, "b.md"), "content": "b", "expected_revision": "none"})
	if r := svc.Call(context.Background(), ToolCallRequest{ClientName: "c", Tool: "write_file", Args: wA}); !r.OK {
		t.Fatalf("write a.md failed: %+v", r)
	}
	if r := svc.Call(context.Background(), ToolCallRequest{ClientName: "c", Tool: "write_file", Args: wB}); !r.OK {
		t.Fatalf("write b.md failed: %+v", r)
	}
	if sessionPrompts != 2 {
		t.Fatalf("session grant for a.md must not waive approval for b.md; prompts=%d", sessionPrompts)
	}
}

func TestAtomicWriteFileConcurrentCompareAndSwap(t *testing.T) {
	dir := t.TempDir()
	fs := vfs.NewLocalFS()
	target := filepath.Join(dir, "cas.txt")

	// Concurrent create-only: exactly 1 succeeds, 1 gets conflict.
	var wg sync.WaitGroup
	var okCount, conflictCount int
	var mu sync.Mutex
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		wg.Add(1)
		payload := []byte("writer-" + string(rune('A'+i)))
		go func(data []byte) {
			defer wg.Done()
			<-start
			_, err := AtomicWriteFile(context.Background(), fs, target, data, "none")
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				okCount++
			} else {
				var ae *Error
				if errors.As(err, &ae) && ae.Code == CodeConflict {
					conflictCount++
				}
			}
		}(payload)
	}
	close(start)
	wg.Wait()
	if okCount != 1 || conflictCount != 1 {
		t.Fatalf("concurrent create-only expected 1 ok + 1 conflict, got ok=%d conflict=%d", okCount, conflictCount)
	}

	// Concurrent overwrite with same expected_revision: exactly 1 succeeds, 1 gets conflict.
	rev, exists, err := ComputeFileRevision(context.Background(), fs, target)
	if err != nil || !exists {
		t.Fatalf("ComputeFileRevision: %v", err)
	}
	okCount, conflictCount = 0, 0
	start2 := make(chan struct{})
	for i := 0; i < 2; i++ {
		wg.Add(1)
		payload := []byte("v2-writer-" + string(rune('A'+i)))
		go func(data []byte) {
			defer wg.Done()
			<-start2
			_, err := AtomicWriteFile(context.Background(), fs, target, data, rev)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				okCount++
			} else {
				var ae *Error
				if errors.As(err, &ae) && ae.Code == CodeConflict {
					conflictCount++
				}
			}
		}(payload)
	}
	close(start2)
	wg.Wait()
	if okCount != 1 || conflictCount != 1 {
		t.Fatalf("concurrent overwrite expected 1 ok + 1 conflict, got ok=%d conflict=%d", okCount, conflictCount)
	}
}

type fakeRemoteCanonicalFS struct {
	*vfs.LocalFS
	failRealPath bool
}

func (f *fakeRemoteCanonicalFS) Kind() vfs.EndpointKind { return vfs.EndpointSFTP }
func (f *fakeRemoteCanonicalFS) RealPath(_ context.Context, p string) (string, error) {
	if f.failRealPath {
		return "", errors.New("realpath unavailable")
	}
	return filepath.EvalSymlinks(filepath.FromSlash(p))
}
func (f *fakeRemoteCanonicalFS) Stat(ctx context.Context, p string) (vfs.Entry, error) {
	return f.LocalFS.Stat(ctx, filepath.FromSlash(p))
}

func TestRemoteCanonicalPathResolution(t *testing.T) {
	tmp := t.TempDir()
	allowed := filepath.Join(tmp, "allowed")
	outside := filepath.Join(tmp, "outside")
	_ = os.MkdirAll(allowed, 0o755)
	_ = os.MkdirAll(outside, 0o755)
	_ = os.WriteFile(filepath.Join(outside, "s.txt"), []byte("x"), 0o600)
	escapeLink := filepath.Join(allowed, "escape")
	_ = os.Symlink(outside, escapeLink)

	rules := []store.AgentPathRule{{EndpointID: "sftp:s1", PathPrefix: filepath.ToSlash(allowed), OpMask: "rw", Enabled: true}}

	// (a) When RealPath fails on remote SFTP, ValidatePath MUST fail closed with path_out_of_scope.
	brokenFS := &fakeRemoteCanonicalFS{LocalFS: vfs.NewLocalFS(), failRealPath: true}
	if _, err := ValidatePath(context.Background(), brokenFS, "sftp:s1", path.Join(filepath.ToSlash(escapeLink), "s.txt"), false, rules); err == nil || err.Code != CodePathOutOfScope {
		t.Fatalf("expected fail-closed path_out_of_scope when remote RealPath fails, got %v", err)
	}

	// (b) When RealPath works, creating a NEW non-existent file inside allowed dir succeeds via deepest existing ancestor.
	goodFS := &fakeRemoteCanonicalFS{LocalFS: vfs.NewLocalFS(), failRealPath: false}
	newFile := path.Join(filepath.ToSlash(allowed), "brand-new.md")
	if clean, err := ValidatePath(context.Background(), goodFS, "sftp:s1", newFile, true, rules); err != nil || clean != newFile {
		t.Fatalf("expected new file under remote allowlist to validate cleanly, got clean=%q err=%v", clean, err)
	}
}
