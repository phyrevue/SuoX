package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"time"
)

const (
	ownerFileName         = "owner.json"
	ownerLockName         = "owner.lock"
	ownerProtocolVersion  = 2
	ownerHeartbeatPeriod  = 2 * time.Second
	windowStaleTimeout    = 7 * time.Second
	defaultOwnerCallDelay = 5 * time.Second
)

// ErrNoOwner indicates that no live SuoX GUI Control Owner is currently running.
var ErrNoOwner = errors.New("ipc: no active SuoX GUI owner")
var ErrIncompatibleOwner = errors.New("ipc: incompatible owner protocol")

// OwnerRecord is persisted atomically in owner.json inside the IPC directory.
type OwnerRecord struct {
	Protocol   int    `json:"protocol"`
	WindowID   string `json:"windowId"`
	PID        int    `json:"pid"`
	UID        int    `json:"uid"`
	StartNonce string `json:"startNonce"`
	SocketName string `json:"socketName"`
	SocketPath string `json:"socketPath"`
	UpdatedAt  int64  `json:"updatedAt"`
}

// WindowInfo describes a live GUI window registered with the Control Owner.
type WindowInfo struct {
	WindowID   string `json:"windowId"`
	SocketName string `json:"socketName"`
	PID        int    `json:"pid"`
	IsOwner    bool   `json:"isOwner"`
	FocusSeq   uint64 `json:"focusSeq"`
	FocusOrder uint64 `json:"focusOrder"`
	Title      string `json:"title,omitempty"`
}

type registeredWindow struct {
	info       WindowInfo
	sockPath   string
	startNonce string
	lastSeen   time.Time
}

type windowHeartbeatPayload struct {
	WindowID   string `json:"windowId"`
	SocketName string `json:"socketName"`
	PID        int    `json:"pid"`
	StartNonce string `json:"startNonce"`
	FocusSeq   uint64 `json:"focusSeq"`
	Title      string `json:"title,omitempty"`
}

// ReadOwner reads owner.json from the resolved IPC directory for appDir.
func ReadOwner(appDir string) (OwnerRecord, error) {
	ipcDir := resolveIPCDir(appDir)
	return readOwnerFile(filepath.Join(ipcDir, ownerFileName))
}

func readOwnerFile(path string) (OwnerRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return OwnerRecord{}, err
	}
	var rec OwnerRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return OwnerRecord{}, err
	}
	if rec.SocketPath == "" || rec.StartNonce == "" || rec.WindowID == "" {
		return OwnerRecord{}, errors.New("ipc: incomplete owner record")
	}
	if rec.Protocol != ownerProtocolVersion {
		return OwnerRecord{}, ErrIncompatibleOwner
	}
	return rec, nil
}

// ResolveLiveOwner finds and verifies a live GUI Control Owner for appDir.
// External clients (such as `suox mcp`) use this to attach without opening a peer listener.
func ResolveLiveOwner(ctx context.Context, appDir string) (OwnerRecord, error) {
	rec, err := ReadOwner(appDir)
	if err != nil {
		if errors.Is(err, ErrIncompatibleOwner) {
			return OwnerRecord{}, err
		}
		return OwnerRecord{}, ErrNoOwner
	}
	if rec.UID != os.Geteuid() {
		return OwnerRecord{}, fmt.Errorf("ipc: owner uid mismatch (%d != %d)", rec.UID, os.Geteuid())
	}
	var pong OwnerRecord
	if err := CallSocketRPC(ctx, rec.SocketPath, "ping_owner", nil, &pong); err != nil {
		return OwnerRecord{}, fmt.Errorf("%w: %v", ErrNoOwner, err)
	}
	if pong.Protocol != ownerProtocolVersion {
		return OwnerRecord{}, ErrIncompatibleOwner
	}
	if pong.StartNonce != rec.StartNonce || pong.PID != rec.PID {
		return OwnerRecord{}, ErrNoOwner
	}
	return rec, nil
}

// CallOwnerRPC resolves the live GUI Control Owner for appDir and invokes an RPC method on it.
func CallOwnerRPC(ctx context.Context, appDir, method string, reqPayload any, outResult any) (string, error) {
	rec, err := ResolveLiveOwner(ctx, appDir)
	if err != nil {
		if errors.Is(err, ErrIncompatibleOwner) {
			return "incompatible_owner", err
		}
		return "gui_required", err
	}
	return CallSocketRPCWithCode(ctx, rec.SocketPath, method, reqPayload, outResult)
}

// CallSocketRPC invokes a JSON RPC method against a specific Unix domain socket.
func CallSocketRPC(ctx context.Context, sockPath, method string, reqPayload any, outResult any) error {
	_, err := CallSocketRPCWithCode(ctx, sockPath, method, reqPayload, outResult)
	return err
}

// CallSocketRPCWithCode invokes a JSON RPC method and also returns any structured ErrorCode.
func CallSocketRPCWithCode(ctx context.Context, sockPath, method string, reqPayload any, outResult any) (string, error) {
	var rawPayload json.RawMessage
	if reqPayload != nil {
		b, err := json.Marshal(reqPayload)
		if err != nil {
			return "invalid_request", err
		}
		rawPayload = b
	}

	var d net.Dialer
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	conn, err := d.DialContext(dialCtx, "unix", sockPath)
	if err != nil {
		return "ipc_unreachable", err
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(defaultOwnerCallDelay))
	}

	req := wireMessage{
		Kind:    "rpc",
		Method:  method,
		Payload: rawPayload,
	}
	line, err := encodeLine(req)
	if err != nil {
		return "encode_error", err
	}
	if _, err := conn.Write(line); err != nil {
		return "ipc_write_error", err
	}

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 0, 8192), maxScannerLineSize)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return "ipc_read_error", err
		}
		return "ipc_eof", errors.New("ipc rpc: unexpected eof")
	}

	var resp rpcResponse
	if err := json.Unmarshal(scanner.Bytes(), &resp); err != nil {
		return "ipc_decode_error", err
	}
	if !resp.OK {
		code := resp.ErrorCode
		if code == "" {
			code = "rpc_error"
		}
		msg := resp.Error
		if msg == "" {
			msg = code
		}
		return code, errors.New(msg)
	}
	if outResult != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, outResult); err != nil {
			return "ipc_decode_error", err
		}
	}
	return "", nil
}

func (h *Hub) ownerFilePath() string {
	return filepath.Join(h.ipcDir, ownerFileName)
}

func (h *Hub) myOwnerRecord() OwnerRecord {
	return OwnerRecord{
		Protocol:   ownerProtocolVersion,
		WindowID:   h.id,
		PID:        os.Getpid(),
		StartNonce: h.startNonce,
		UID:        os.Geteuid(),
		SocketName: h.sockName,
		SocketPath: h.sockPath,
		UpdatedAt:  time.Now().Unix(),
	}
}

// IsOwner reports whether this Hub currently holds the Backend Control Owner role.
func (h *Hub) IsOwner() bool {
	if h == nil {
		return false
	}
	return h.isOwner.Load()
}

// OwnerRecord returns this Hub's owner descriptor.
func (h *Hub) SelfOwnerRecord() OwnerRecord {
	return h.myOwnerRecord()
}

// TryClaimOwner attempts to acquire owner.json atomically (O_EXCL), performing
// verified stale takeover only if the existing owner fails a live ping.
func (h *Hub) TryClaimOwner() bool {
	if h == nil || h.closed.Load() {
		return false
	}
	h.ownerMu.Lock()
	defer h.ownerMu.Unlock()
	claimed := false
	defer func() {
		if !claimed && h.ownerLock != nil {
			releaseOwnerLock(h.ownerLock)
			h.ownerLock = nil
		}
	}()
	if h.isOwner.Load() {
		h.writeOwnerHeartbeat()
		claimed = true
		return true
	}
	if h.ownerLock == nil {
		lock, ok := acquireOwnerLock(filepath.Join(h.ipcDir, ownerLockName))
		if !ok {
			return false
		}
		h.ownerLock = lock
	}

	ownerPath := h.ownerFilePath()
	rec := h.myOwnerRecord()
	raw, err := json.Marshal(rec)
	if err != nil {
		return false
	}

	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(ownerPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, werr := f.Write(raw)
			cerr := f.Close()
			if werr == nil && cerr == nil {
				h.isOwner.Store(true)
				h.registerSelfWindow()
				if h.handlers.OnOwnerChanged != nil {
					h.handlers.OnOwnerChanged(true)
				}
				claimed = true
				return true
			}
			_ = os.Remove(ownerPath)
			return false
		}
		if !errors.Is(err, os.ErrExist) {
			return false
		}

		// Verify whether existing owner is alive.
		existing, rerr := readOwnerFile(ownerPath)
		if rerr == nil && existing.StartNonce == h.startNonce {
			h.isOwner.Store(true)
			h.registerSelfWindow()
			claimed = true
			return true
		}
		if rerr == nil && existing.SocketPath != "" && existing.SocketPath != h.sockPath {
			pctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
			var pong OwnerRecord
			perr := CallSocketRPC(pctx, existing.SocketPath, "ping_owner", nil, &pong)
			cancel()
			if perr == nil && pong.StartNonce == existing.StartNonce && pong.PID == existing.PID {
				return false
			}
		}

		// The kernel lock is authoritative. Any record left by a previous
		// process is stale once this lock has been acquired.
		_ = os.Remove(ownerPath)
	}
	return false
}

func (h *Hub) writeOwnerHeartbeat() {
	if h == nil || !h.isOwner.Load() || h.closed.Load() {
		return
	}
	ownerPath := h.ownerFilePath()
	existing, err := readOwnerFile(ownerPath)
	if err == nil && existing.StartNonce != h.startNonce {
		h.isOwner.Store(false)
		return
	}
	raw, err := json.Marshal(h.myOwnerRecord())
	if err != nil {
		return
	}
	tmp := fmt.Sprintf("%s.tmp.%s", ownerPath, h.startNonce[:8])
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, ownerPath)
}

func (h *Hub) releaseOwnerFile() {
	if h == nil || !h.isOwner.Load() {
		return
	}
	h.ownerMu.Lock()
	defer h.ownerMu.Unlock()
	ownerPath := h.ownerFilePath()
	if existing, err := readOwnerFile(ownerPath); err == nil && existing.StartNonce == h.startNonce {
		_ = os.Remove(ownerPath)
	}
	h.isOwner.Store(false)
	releaseOwnerLock(h.ownerLock)
	h.ownerLock = nil
}

func (h *Hub) registerSelfWindow() {
	h.recordWindowHeartbeat(windowHeartbeatPayload{
		WindowID:   h.id,
		SocketName: h.sockName,
		PID:        os.Getpid(),
		StartNonce: h.startNonce,
		FocusSeq:   h.localFocusSeq.Load(),
	}, h.sockPath)
}

// ReportWindowFocus bumps this window's focus sequence and notifies the Control Owner.
func (h *Hub) ReportWindowFocus() uint64 {
	if h == nil || h.closed.Load() {
		return 0
	}
	seq := h.localFocusSeq.Add(1)
	if h.isOwner.Load() {
		h.registerSelfWindow()
		return seq
	}
	go h.sendWindowHeartbeatToOwner()
	return seq
}

func (h *Hub) sendWindowHeartbeatToOwner() {
	if h == nil || h.closed.Load() {
		return
	}
	if h.isOwner.Load() {
		h.registerSelfWindow()
		return
	}
	rec, err := readOwnerFile(h.ownerFilePath())
	if err != nil {
		// Owner disappeared; try taking over cleanly.
		h.TryClaimOwner()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	payload := windowHeartbeatPayload{
		WindowID:   h.id,
		SocketName: h.sockName,
		PID:        os.Getpid(),
		StartNonce: h.startNonce,
		FocusSeq:   h.localFocusSeq.Load(),
	}
	if err := CallSocketRPC(ctx, rec.SocketPath, "window_heartbeat", payload, nil); err != nil {
		// Owner unreachable — attempt stale takeover.
		h.TryClaimOwner()
	}
}

func (h *Hub) ownerMaintenanceLoop() {
	defer h.wg.Done()
	ticker := time.NewTicker(ownerHeartbeatPeriod)
	defer ticker.Stop()

	for {
		select {
		case <-h.stopCh:
			return
		case <-ticker.C:
			if h.closed.Load() {
				return
			}
			if h.isOwner.Load() {
				h.writeOwnerHeartbeat()
				h.registerSelfWindow()
				h.pruneStaleWindows()
			} else {
				h.sendWindowHeartbeatToOwner()
			}
		}
	}
}

func (h *Hub) recordWindowHeartbeat(hb windowHeartbeatPayload, sockPath string) bool {
	if hb.WindowID == "" {
		return false
	}
	h.winMu.Lock()
	defer h.winMu.Unlock()
	if h.windows == nil {
		h.windows = make(map[string]*registeredWindow)
	}
	cur, exists := h.windows[hb.WindowID]
	now := time.Now()
	focusOrder := uint64(0)
	if !exists {
		h.focusCounter++
		focusOrder = h.focusCounter
		cur = &registeredWindow{
			sockPath:   sockPath,
			startNonce: hb.StartNonce,
		}
		h.windows[hb.WindowID] = cur
	} else {
		if (cur.info.PID != 0 && hb.PID != cur.info.PID) || (cur.startNonce != "" && hb.StartNonce != cur.startNonce) || (cur.info.SocketName != "" && hb.SocketName != cur.info.SocketName) {
			return false
		}
		focusOrder = cur.info.FocusOrder
		if hb.FocusSeq > cur.info.FocusSeq {
			h.focusCounter++
			focusOrder = h.focusCounter
		}
		if sockPath != "" {
			cur.sockPath = sockPath
		}
	}
	cur.lastSeen = now
	cur.info = WindowInfo{
		WindowID:   hb.WindowID,
		SocketName: hb.SocketName,
		PID:        hb.PID,
		IsOwner:    hb.WindowID == h.id,
		FocusSeq:   hb.FocusSeq,
		FocusOrder: focusOrder,
		Title:      hb.Title,
	}
	return true
}

func (h *Hub) pruneStaleWindows() {
	h.winMu.Lock()
	defer h.winMu.Unlock()
	now := time.Now()
	for id, w := range h.windows {
		if id == h.id {
			continue
		}
		if now.Sub(w.lastSeen) > windowStaleTimeout {
			delete(h.windows, id)
		}
	}
}

// ListWindows returns all live GUI windows known to the Control Owner sorted by most-recently focused first.
func (h *Hub) ListWindows() []WindowInfo {
	if h == nil {
		return nil
	}
	if h.isOwner.Load() {
		h.registerSelfWindow()
	}
	h.pruneStaleWindows()
	h.winMu.Lock()
	out := make([]WindowInfo, 0, len(h.windows))
	for _, w := range h.windows {
		out = append(out, w.info)
	}
	h.winMu.Unlock()

	sort.Slice(out, func(i, j int) bool {
		if out[i].FocusOrder != out[j].FocusOrder {
			return out[i].FocusOrder > out[j].FocusOrder
		}
		if out[i].IsOwner != out[j].IsOwner {
			return out[i].IsOwner
		}
		return out[i].WindowID < out[j].WindowID
	})
	return out
}

// ResolveTargetWindow picks the active target GUI window for UI/approval actions:
// 1. Explicit requestedWindowID (fails closed if not live)
// 2. Pinned window ID (if set and live)
// 3. Most recently focused live window
func (h *Hub) ResolveTargetWindow(requestedWindowID, pinnedWindowID string) (WindowInfo, string, error) {
	if h == nil {
		return WindowInfo{}, "", errors.New("ipc hub unavailable")
	}
	if h.isOwner.Load() {
		h.registerSelfWindow()
	}
	h.pruneStaleWindows()

	h.winMu.Lock()
	defer h.winMu.Unlock()

	if requestedWindowID != "" {
		w, ok := h.windows[requestedWindowID]
		if !ok {
			return WindowInfo{}, "", fmt.Errorf("window %q is not available", requestedWindowID)
		}
		return w.info, w.sockPath, nil
	}
	if pinnedWindowID != "" {
		if w, ok := h.windows[pinnedWindowID]; ok {
			return w.info, w.sockPath, nil
		}
	}

	var best *registeredWindow
	for _, w := range h.windows {
		if best == nil || w.info.FocusOrder > best.info.FocusOrder ||
			(w.info.FocusOrder == best.info.FocusOrder && w.info.IsOwner && !best.info.IsOwner) {
			best = w
		}
	}
	if best == nil {
		return WindowInfo{}, "", errors.New("no live GUI window registered")
	}
	return best.info, best.sockPath, nil
}

// ForwardToWindow forwards an RPC method to a specific target window socket (or returns local=true if it is this Hub).
func (h *Hub) ForwardToWindow(ctx context.Context, windowID, method string, payload any, outResult any) (isSelf bool, errCode string, err error) {
	if windowID == "" || windowID == h.id {
		return true, "", nil
	}
	h.winMu.Lock()
	w, ok := h.windows[windowID]
	var sockPath string
	if ok {
		sockPath = w.sockPath
	}
	h.winMu.Unlock()
	if !ok || sockPath == "" {
		return false, "window_unavailable", fmt.Errorf("target window %q unavailable", windowID)
	}
	code, err := CallSocketRPCWithCode(ctx, sockPath, method, payload, outResult)
	if err != nil {
		if code == "ipc_unreachable" || code == "ipc_eof" {
			h.winMu.Lock()
			delete(h.windows, windowID)
			h.winMu.Unlock()
			return false, "window_unavailable", fmt.Errorf("target window %q disconnected", windowID)
		}
		return false, code, err
	}
	return false, "", nil
}
