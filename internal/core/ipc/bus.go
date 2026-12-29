package ipc

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"

	"suox/internal/core/transfer"
)

const (
	sockSuffix         = ".sock"
	maxSockPathLen     = 96
	dialTimeout        = 300 * time.Millisecond
	writeTimeout       = 2 * time.Second
	staleSocketMinAge  = 2 * time.Second
	maxScannerLineSize = 16 * 1024 * 1024
)

// Handlers defines the callbacks invoked by Hub when peer SuoX windows or
// authenticated local Agent clients send events or control RPCs.
type Handlers struct {
	RunningTasks    func() map[string]transfer.ProgressEvent
	PauseTask       func(taskID string) (handled bool, err error)
	CancelTask      func(taskID string) (handled bool, err error)
	OnProgress      func(ev transfer.ProgressEvent)
	OnTasksChanged  func()
	OnPeerLost      func()
	OnOwnerChanged  func(isOwner bool)
	HandleCustomRPC func(ctx context.Context, method string, payload json.RawMessage, peer PeerIdentity) (result any, errCode string, err error)
}

type wireMessage struct {
	Kind       string                  `json:"kind"`
	SenderID   string                  `json:"senderId,omitempty"`
	SocketName string                  `json:"socketName,omitempty"`
	Progress   *transfer.ProgressEvent `json:"progress,omitempty"`
	Method     string                  `json:"method,omitempty"`
	TaskID     string                  `json:"taskId,omitempty"`
	Payload    json.RawMessage         `json:"payload,omitempty"`
}

type rpcResponse struct {
	OK           bool                              `json:"ok"`
	Handled      bool                              `json:"handled,omitempty"`
	ErrorCode    string                            `json:"errorCode,omitempty"`
	Error        string                            `json:"error,omitempty"`
	RunningTasks map[string]transfer.ProgressEvent `json:"runningTasks,omitempty"`
	Result       json.RawMessage                   `json:"result,omitempty"`
}

// Hub coordinates multi-window task visibility, real-time progress streaming,
// Backend Control Owner election, window focus routing, and authenticated
// control RPCs between sibling SuoX processes and local Agent bridges.
type Hub struct {
	id         string
	startNonce string
	ipcDir     string
	sockName   string
	sockPath   string
	listener   net.Listener
	handlers   Handlers

	isOwner       atomic.Bool
	ownerMu       sync.Mutex
	ownerLock     *os.File
	localFocusSeq atomic.Uint64
	stopCh        chan struct{}

	closed atomic.Bool
	mu     sync.Mutex
	peers  map[string]*peerSender
	conns  map[net.Conn]struct{}

	winMu        sync.Mutex
	windows      map[string]*registeredWindow
	focusCounter uint64

	wg sync.WaitGroup
}

type peerSender struct {
	hub      *Hub
	sockName string
	sockPath string

	mu                  sync.Mutex
	pendingHello        bool
	pendingTasksChanged bool
	pendingProgress     map[string]transfer.ProgressEvent
	stopped             bool
	wake                chan struct{}
	stopCh              chan struct{}
}

func resolveIPCDir(appDir string) string {
	preferred := filepath.Join(appDir, "ipc")
	sample := filepath.Join(preferred, "p99999999-12345678"+sockSuffix)
	if len(sample) <= maxSockPathLen {
		return preferred
	}
	sum := sha256.Sum256([]byte(filepath.Clean(appDir)))
	return filepath.Join(os.TempDir(), "suox-ipc-"+hex.EncodeToString(sum[:6]))
}

func isValidSocketName(name string) bool {
	if name == "" || !strings.HasSuffix(name, sockSuffix) {
		return false
	}
	return !strings.ContainsAny(name, "/\\\x00") && name != "." && name != ".."
}

// Start creates a per-process Unix domain socket listener under appDir (or a
// short hash-scoped temp directory when appDir would exceed sun_path limits)
// and announces this instance to any already-running sibling windows.
func Start(appDir string, handlers Handlers) (*Hub, error) {
	ipcDir := resolveIPCDir(appDir)
	if err := os.MkdirAll(ipcDir, 0o700); err != nil {
		return nil, fmt.Errorf("create ipc dir: %w", err)
	}
	_ = os.Chmod(ipcDir, 0o700)

	shortID := strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	id := fmt.Sprintf("p%d-%s", os.Getpid(), shortID)
	sockName := id + sockSuffix
	sockPath := filepath.Join(ipcDir, sockName)
	_ = os.Remove(sockPath)

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("listen ipc socket %s: %w", sockPath, err)
	}
	_ = os.Chmod(sockPath, 0o600)

	h := &Hub{
		id:         id,
		startNonce: strings.ReplaceAll(uuid.NewString(), "-", ""),
		ipcDir:     ipcDir,
		sockName:   sockName,
		sockPath:   sockPath,
		listener:   ln,
		handlers:   handlers,
		stopCh:     make(chan struct{}),
		peers:      make(map[string]*peerSender),
		conns:      make(map[net.Conn]struct{}),
		windows:    make(map[string]*registeredWindow),
	}

	h.wg.Add(1)
	go h.acceptLoop()

	if !h.TryClaimOwner() {
		go h.sendWindowHeartbeatToOwner()
	}

	h.wg.Add(1)
	go h.ownerMaintenanceLoop()

	h.discoverPeers(true)
	return h, nil
}

// ID returns this instance's unique peer identifier.
func (h *Hub) ID() string {
	return h.id
}

// Close shuts down the listener, terminates outbound senders, and removes this
// instance's socket file.
func (h *Hub) Close() error {
	if h == nil || !h.closed.CompareAndSwap(false, true) {
		return nil
	}
	close(h.stopCh)
	h.releaseOwnerFile()
	_ = h.listener.Close()

	h.mu.Lock()
	senders := make([]*peerSender, 0, len(h.peers))
	for k, p := range h.peers {
		senders = append(senders, p)
		delete(h.peers, k)
	}
	activeConns := make([]net.Conn, 0, len(h.conns))
	for c := range h.conns {
		activeConns = append(activeConns, c)
		delete(h.conns, c)
	}
	h.mu.Unlock()

	for _, p := range senders {
		p.stop()
	}
	for _, c := range activeConns {
		_ = c.Close()
	}

	_ = os.Remove(h.sockPath)
	h.wg.Wait()
	return nil
}

// BroadcastProgress queues a non-blocking progress update for all connected
// sibling windows, coalescing bursts per task.
func (h *Hub) BroadcastProgress(ev transfer.ProgressEvent) {
	if h == nil || h.closed.Load() || ev.TaskID == "" {
		return
	}
	h.mu.Lock()
	if len(h.peers) == 0 {
		h.mu.Unlock()
		return
	}
	senders := make([]*peerSender, 0, len(h.peers))
	for _, p := range h.peers {
		senders = append(senders, p)
	}
	h.mu.Unlock()

	for _, p := range senders {
		p.enqueueProgress(ev)
	}
}

// BroadcastTasksChanged notifies all sibling windows to refresh their task list.
func (h *Hub) BroadcastTasksChanged() {
	if h == nil || h.closed.Load() {
		return
	}
	h.discoverPeers(false)
	h.mu.Lock()
	senders := make([]*peerSender, 0, len(h.peers))
	for _, p := range h.peers {
		senders = append(senders, p)
	}
	h.mu.Unlock()

	for _, p := range senders {
		p.enqueueTasksChanged()
	}
}

// BroadcastTasksChangedSync delivers a tasks_changed notification to every live
// sibling window synchronously (bounded by timeout), intended for clean shutdown.
func (h *Hub) BroadcastTasksChangedSync(timeout time.Duration) {
	if h == nil || h.closed.Load() {
		return
	}
	names := h.listPeerSockets()
	if len(names) == 0 {
		return
	}
	if timeout <= 0 {
		timeout = 300 * time.Millisecond
	}
	payload, err := encodeLine(wireMessage{
		Kind:       "tasks_changed",
		SenderID:   h.id,
		SocketName: h.sockName,
	})
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	for _, name := range names {
		sockPath := filepath.Join(h.ipcDir, name)
		wg.Add(1)
		go func(path string) {
			defer wg.Done()
			conn, err := net.DialTimeout("unix", path, timeout)
			if err != nil {
				return
			}
			defer conn.Close()
			_ = conn.SetWriteDeadline(time.Now().Add(timeout))
			_, _ = conn.Write(payload)
		}(sockPath)
	}
	wg.Wait()
}

// ExternalRunningTasks queries all live sibling windows and returns a merged
// snapshot of every task currently running outside this process.
func (h *Hub) ExternalRunningTasks(ctx context.Context) map[string]transfer.ProgressEvent {
	if h == nil || h.closed.Load() {
		return nil
	}
	names := h.listPeerSockets()
	if len(names) == 0 {
		return nil
	}

	var (
		mu     sync.Mutex
		merged map[string]transfer.ProgressEvent
		wg     sync.WaitGroup
	)
	for _, name := range names {
		sockPath := filepath.Join(h.ipcDir, name)
		wg.Add(1)
		go func(sockName, path string) {
			defer wg.Done()
			resp, err := h.callRPC(ctx, path, wireMessage{
				Kind:       "rpc",
				SenderID:   h.id,
				SocketName: h.sockName,
				Method:     "running_tasks",
			})
			if err != nil {
				maybeCleanupStaleSocket(path, err, false)
				return
			}
			h.ensurePeer(sockName, true)
			if len(resp.RunningTasks) == 0 {
				return
			}
			mu.Lock()
			if merged == nil {
				merged = make(map[string]transfer.ProgressEvent, len(resp.RunningTasks))
			}
			for id, ev := range resp.RunningTasks {
				merged[id] = ev
			}
			mu.Unlock()
		}(name, sockPath)
	}
	wg.Wait()
	return merged
}

// PauseRemoteTask asks the live sibling window owning taskID (if any) to pause
// it cleanly. Returns handled=true if a peer owned the task.
func (h *Hub) PauseRemoteTask(ctx context.Context, taskID string) (bool, error) {
	return h.dispatchControlRPC(ctx, "pause", taskID)
}

// CancelRemoteTask asks the live sibling window owning taskID (if any) to
// cancel it cleanly. Returns handled=true if a peer owned the task.
func (h *Hub) CancelRemoteTask(ctx context.Context, taskID string) (bool, error) {
	return h.dispatchControlRPC(ctx, "cancel", taskID)
}

func (h *Hub) dispatchControlRPC(ctx context.Context, method, taskID string) (bool, error) {
	if h == nil || h.closed.Load() || taskID == "" {
		return false, nil
	}
	names := h.listPeerSockets()
	if len(names) == 0 {
		return false, nil
	}

	type result struct {
		handled bool
		err     error
	}
	results := make(chan result, len(names))
	for _, name := range names {
		sockPath := filepath.Join(h.ipcDir, name)
		go func(path string) {
			resp, err := h.callRPC(ctx, path, wireMessage{
				Kind:       "rpc",
				SenderID:   h.id,
				SocketName: h.sockName,
				Method:     method,
				TaskID:     taskID,
			})
			if err != nil {
				maybeCleanupStaleSocket(path, err, false)
				results <- result{}
				return
			}
			if resp.Handled {
				var rpcErr error
				if !resp.OK && resp.Error != "" {
					rpcErr = errors.New(resp.Error)
				}
				results <- result{handled: true, err: rpcErr}
				return
			}
			results <- result{}
		}(sockPath)
	}

	for range names {
		res := <-results
		if res.handled {
			return true, res.err
		}
	}
	return false, nil
}

func (h *Hub) listPeerSockets() []string {
	entries, err := os.ReadDir(h.ipcDir)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if name == h.sockName || !isValidSocketName(name) {
			continue
		}
		out = append(out, name)
	}
	return out
}

func (h *Hub) discoverPeers(sendHello bool) {
	for _, name := range h.listPeerSockets() {
		h.ensurePeer(name, sendHello)
	}
}

func (h *Hub) ensurePeer(sockName string, sendHello bool) {
	if h.closed.Load() || sockName == h.sockName || !isValidSocketName(sockName) {
		return
	}
	h.mu.Lock()
	if h.closed.Load() {
		h.mu.Unlock()
		return
	}
	if _, exists := h.peers[sockName]; exists {
		h.mu.Unlock()
		return
	}
	p := &peerSender{
		hub:             h,
		sockName:        sockName,
		sockPath:        filepath.Join(h.ipcDir, sockName),
		pendingHello:    sendHello,
		pendingProgress: make(map[string]transfer.ProgressEvent),
		wake:            make(chan struct{}, 1),
		stopCh:          make(chan struct{}),
	}
	h.peers[sockName] = p
	h.wg.Add(1)
	h.mu.Unlock()

	if sendHello {
		p.signal()
	}
	go p.run()
}

func (h *Hub) removePeer(sockName string, target *peerSender) {
	h.mu.Lock()
	cur, ok := h.peers[sockName]
	if ok && (target == nil || cur == target) {
		delete(h.peers, sockName)
		h.mu.Unlock()
		cur.stop()
		return
	}
	h.mu.Unlock()
}

func (h *Hub) acceptLoop() {
	defer h.wg.Done()
	for {
		conn, err := h.listener.Accept()
		if err != nil {
			if h.closed.Load() {
				return
			}
			continue
		}
		h.wg.Add(1)
		go h.handleConn(conn)
	}
}

func (h *Hub) handleConn(conn net.Conn) {
	defer h.wg.Done()
	peer, err := verifyPeerCred(conn)
	if err != nil {
		_ = conn.Close()
		return
	}

	h.mu.Lock()
	if h.closed.Load() {
		h.mu.Unlock()
		_ = conn.Close()
		return
	}
	h.conns[conn] = struct{}{}
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		delete(h.conns, conn)
		h.mu.Unlock()
		_ = conn.Close()
	}()

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 0, 4096), maxScannerLineSize)

	var remoteSockName string
	var isEventStream bool

	for scanner.Scan() {
		if h.closed.Load() {
			return
		}
		var msg wireMessage
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg.Kind {
		case "rpc":
			h.handleRPC(conn, msg, peer)
			return
		case "hello":
			isEventStream = true
			if isValidSocketName(msg.SocketName) {
				remoteSockName = msg.SocketName
				h.ensurePeer(msg.SocketName, true)
			}
		case "progress":
			isEventStream = true
			if isValidSocketName(msg.SocketName) {
				remoteSockName = msg.SocketName
				h.ensurePeer(msg.SocketName, true)
			}
			if msg.Progress != nil && h.handlers.OnProgress != nil {
				h.handlers.OnProgress(*msg.Progress)
			}
		case "tasks_changed":
			isEventStream = true
			if isValidSocketName(msg.SocketName) {
				remoteSockName = msg.SocketName
			}
			if h.handlers.OnTasksChanged != nil {
				h.handlers.OnTasksChanged()
			}
		}
	}

	if isEventStream && !h.closed.Load() {
		if remoteSockName != "" {
			// Check if the peer actually went away before removing it.
			peerPath := filepath.Join(h.ipcDir, remoteSockName)
			if probe, err := net.DialTimeout("unix", peerPath, 150*time.Millisecond); err != nil {
				maybeCleanupStaleSocket(peerPath, err, true)
				h.removePeer(remoteSockName, nil)
				if !h.isOwner.Load() {
					h.TryClaimOwner()
				}
				if h.handlers.OnPeerLost != nil {
					h.handlers.OnPeerLost()
				}
			} else {
				_ = probe.Close()
			}
		}
	}
}

func (h *Hub) handleRPC(conn net.Conn, msg wireMessage, peer PeerIdentity) {
	var resp rpcResponse
	switch msg.Method {
	case "ping_owner":
		if !h.isOwner.Load() {
			resp.ErrorCode = "not_owner"
			resp.Error = "this window is not the control owner"
		} else {
			if raw, err := json.Marshal(h.myOwnerRecord()); err == nil {
				resp.OK = true
				resp.Result = raw
			} else {
				resp.ErrorCode = "encode_error"
				resp.Error = err.Error()
			}
		}
	case "window_heartbeat":
		var hb windowHeartbeatPayload
		if err := json.Unmarshal(msg.Payload, &hb); err != nil {
			resp.ErrorCode = "invalid_request"
			resp.Error = err.Error()
		} else if peer.PID != hb.PID || hb.StartNonce == "" || !isValidSocketName(hb.SocketName) {
			resp.ErrorCode = "invalid_request"
			resp.Error = "heartbeat identity does not match authenticated peer"
		} else {
			var sockPath string
			if isValidSocketName(hb.SocketName) {
				sockPath = filepath.Join(h.ipcDir, hb.SocketName)
			}
			if h.recordWindowHeartbeat(hb, sockPath) {
				resp.OK = true
			} else {
				resp.ErrorCode = "forbidden"
				resp.Error = "heartbeat identity is already registered to another window"
			}
		}
	case "running_tasks":
		resp.OK = true
		if h.handlers.RunningTasks != nil {
			resp.RunningTasks = h.handlers.RunningTasks()
		}
	case "pause":
		if h.handlers.PauseTask == nil {
			resp.OK = true
		} else {
			handled, err := h.handlers.PauseTask(msg.TaskID)
			resp.Handled = handled
			if err != nil {
				resp.Error = err.Error()
			} else {
				resp.OK = true
			}
		}
	case "cancel":
		if h.handlers.CancelTask == nil {
			resp.OK = true
		} else {
			handled, err := h.handlers.CancelTask(msg.TaskID)
			resp.Handled = handled
			if err != nil {
				resp.Error = err.Error()
			} else {
				resp.OK = true
			}
		}
	default:
		if h.handlers.HandleCustomRPC != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			watchDone := make(chan struct{})
			go func() {
				var b [1]byte
				_, rerr := conn.Read(b[:])
				if rerr != nil {
					cancel()
				}
				close(watchDone)
			}()
			res, errCode, err := h.handlers.HandleCustomRPC(ctx, msg.Method, msg.Payload, peer)
			_ = conn.SetReadDeadline(time.Now())
			<-watchDone
			_ = conn.SetReadDeadline(time.Time{})
			cancel()
			if err != nil {
				resp.ErrorCode = errCode
				if resp.ErrorCode == "" {
					resp.ErrorCode = "rpc_error"
				}
				resp.Error = err.Error()
			} else {
				resp.OK = true
				if res != nil {
					if raw, merr := json.Marshal(res); merr == nil {
						resp.Result = raw
					}
				}
			}
		} else {
			resp.ErrorCode = "unknown_method"
			resp.Error = "unknown rpc method: " + msg.Method
		}
	}

	line, err := encodeLine(resp)
	if err != nil {
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, _ = conn.Write(line)
}

func (h *Hub) callRPC(ctx context.Context, sockPath string, req wireMessage) (rpcResponse, error) {
	var d net.Dialer
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	conn, err := d.DialContext(dialCtx, "unix", sockPath)
	if err != nil {
		return rpcResponse{}, err
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	}

	line, err := encodeLine(req)
	if err != nil {
		return rpcResponse{}, err
	}
	if _, err := conn.Write(line); err != nil {
		return rpcResponse{}, err
	}

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 0, 4096), maxScannerLineSize)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return rpcResponse{}, err
		}
		return rpcResponse{}, errors.New("ipc rpc: unexpected eof")
	}
	var resp rpcResponse
	if err := json.Unmarshal(scanner.Bytes(), &resp); err != nil {
		return rpcResponse{}, err
	}
	return resp, nil
}

func (p *peerSender) signal() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *peerSender) stop() {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	p.stopped = true
	close(p.stopCh)
	p.mu.Unlock()
}

func (p *peerSender) enqueueProgress(ev transfer.ProgressEvent) {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	p.pendingProgress[ev.TaskID] = ev
	p.mu.Unlock()
	p.signal()
}

func (p *peerSender) enqueueTasksChanged() {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	p.pendingTasksChanged = true
	p.mu.Unlock()
	p.signal()
}

func (p *peerSender) drain() (hello bool, progress []transfer.ProgressEvent, tasksChanged bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	hello = p.pendingHello
	p.pendingHello = false
	tasksChanged = p.pendingTasksChanged
	p.pendingTasksChanged = false
	if len(p.pendingProgress) > 0 {
		progress = make([]transfer.ProgressEvent, 0, len(p.pendingProgress))
		for id, ev := range p.pendingProgress {
			progress = append(progress, ev)
			delete(p.pendingProgress, id)
		}
	}
	return hello, progress, tasksChanged
}

func (p *peerSender) run() {
	defer p.hub.wg.Done()

	var conn net.Conn
	var everConnected bool
	closeConn := func() {
		if conn != nil {
			_ = conn.Close()
			conn = nil
		}
	}
	defer closeConn()

	sendLine := func(msg wireMessage) bool {
		payload, err := encodeLine(msg)
		if err != nil {
			return true
		}
		for attempt := 0; attempt < 2; attempt++ {
			if conn == nil {
				c, err := net.DialTimeout("unix", p.sockPath, dialTimeout)
				if err != nil {
					if isDeadSocketErr(err) {
						maybeCleanupStaleSocket(p.sockPath, err, everConnected)
						return false
					}
					return true
				}
				conn = c
				everConnected = true
			}
			_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if _, err := conn.Write(payload); err == nil {
				return true
			}
			closeConn()
		}
		return true
	}

	for {
		select {
		case <-p.stopCh:
			return
		case <-p.wake:
		}

		hello, progress, tasksChanged := p.drain()
		if hello {
			if !sendLine(wireMessage{Kind: "hello", SenderID: p.hub.id, SocketName: p.hub.sockName}) {
				p.hub.removePeer(p.sockName, p)
				return
			}
		}
		for i := range progress {
			ev := progress[i]
			if !sendLine(wireMessage{Kind: "progress", SenderID: p.hub.id, SocketName: p.hub.sockName, Progress: &ev}) {
				p.hub.removePeer(p.sockName, p)
				return
			}
		}
		if tasksChanged {
			if !sendLine(wireMessage{Kind: "tasks_changed", SenderID: p.hub.id, SocketName: p.hub.sockName}) {
				p.hub.removePeer(p.sockName, p)
				return
			}
		}
	}
}

func encodeLine(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func isDeadSocketErr(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT)
}

func maybeCleanupStaleSocket(sockPath string, dialErr error, force bool) {
	if !errors.Is(dialErr, syscall.ECONNREFUSED) {
		return
	}
	if !force {
		info, err := os.Stat(sockPath)
		if err != nil || time.Since(info.ModTime()) < staleSocketMinAge {
			return
		}
	}
	_ = os.Remove(sockPath)
}
