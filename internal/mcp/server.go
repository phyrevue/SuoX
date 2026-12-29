package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"suox/internal/core/agent"
	"suox/internal/core/ipc"
)

const (
	defaultProtocolVersion = "2024-11-05"
	maxLineBytes           = 16 * 1024 * 1024 // 16 MiB to cover write_file payloads + base64 overhead
	ownerCallTimeout       = 120 * time.Second
)

var supportedProtocolVersions = map[string]bool{
	"2024-11-05": true,
	"2025-03-26": true,
	"2025-06-18": true,
}

// Invoker forwards an Agent tool call to the live SuoX GUI Control Owner.
type Invoker func(ctx context.Context, req agent.ToolCallRequest) agent.ToolCallResponse

// DefaultOwnerInvoker returns an Invoker that resolves the live GUI Control Owner
// for appDir over Unix Domain Socket IPC (`SO_PEERCRED`-verified) and dispatches `agent_call`.
func DefaultOwnerInvoker(appDir string) Invoker {
	return func(ctx context.Context, req agent.ToolCallRequest) agent.ToolCallResponse {
		callCtx, cancel := context.WithTimeout(ctx, ownerCallTimeout)
		defer cancel()

		var resp agent.ToolCallResponse
		code, err := ipc.CallOwnerRPC(callCtx, appDir, "agent_call", req, &resp)
		if err != nil {
			if code == "gui_required" || errors.Is(err, ipc.ErrNoOwner) {
				return agent.ToolCallResponse{
					OK: false,
					Error: agent.NewError(
						agent.CodeGUIRequired,
						"No running SuoX GUI window was found. Launch SuoX and enable Agent integration in Settings -> Agent / MCP.",
						true,
						map[string]any{"appDir": appDir},
					),
				}
			}
			if code == "" {
				code = agent.CodeInternalError
			}
			return agent.ToolCallResponse{
				OK:    false,
				Error: agent.NewError(code, err.Error(), true, nil),
			}
		}
		return resp
	}
}

// Server implements a newline-delimited JSON-RPC 2.0 MCP server over stdio.
type Server struct {
	version string
	invoker Invoker
	tools   []ToolDefinition
	toolSet map[string]struct{}

	mu            sync.Mutex
	clientName    string
	writeMu       sync.Mutex
	cancelMu      sync.Mutex
	cancels       map[string]context.CancelFunc
	reqWG         sync.WaitGroup
	orderMu       sync.Mutex
	orderCond     *sync.Cond
	orderNext     uint64
	orderGiven    uint64
	toolOrderMu   sync.Mutex
	toolOrderCond *sync.Cond
	toolNext      uint64
	toolGiven     uint64
}

// NewServer creates an MCP stdio server bound to the given version and Owner invoker.
func NewServer(version string, invoker Invoker) *Server {
	if strings.TrimSpace(version) == "" {
		version = "0.2.0"
	}
	catalog := ToolCatalog()
	set := make(map[string]struct{}, len(catalog))
	for _, t := range catalog {
		set[t.Name] = struct{}{}
	}
	s := &Server{
		version:    version,
		invoker:    invoker,
		tools:      catalog,
		toolSet:    set,
		clientName: "mcp-client",
		cancels:    make(map[string]context.CancelFunc),
	}
	s.orderCond = sync.NewCond(&s.orderMu)
	s.toolOrderCond = sync.NewCond(&s.toolOrderMu)
	return s
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type callToolResult struct {
	Content []textContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

// Serve reads newline-delimited JSON-RPC 2.0 requests from in and writes responses to out
// until EOF or ctx cancellation. Diagnostic output is never written to out.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	defer s.reqWG.Wait()
	if done := ctx.Done(); done != nil {
		go func() { <-done; s.cancelAll() }()
	}
	reader := bufio.NewReaderSize(in, 64*1024)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line, err := readLineLimited(reader, maxLineBytes)
		if err != nil {
			if errors.Is(err, io.EOF) {
				if len(bytes.TrimSpace(line)) > 0 {
					s.handleLine(ctx, line, out)
				}
				return nil
			}
			if errors.Is(err, errLineTooLong) {
				_ = s.writeResponse(out, rpcResponse{
					JSONRPC: "2.0",
					ID:      json.RawMessage("null"),
					Error:   &rpcError{Code: -32600, Message: "request exceeds maximum message size"},
				})
				continue
			}
			return err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		s.handleLine(ctx, trimmed, out)
	}
}

var errLineTooLong = errors.New("mcp: line exceeds maximum size")

func readLineLimited(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf bytes.Buffer
	for {
		chunk, err := r.ReadSlice('\n')
		if buf.Len()+len(chunk) > maxBytes {
			// Drain remainder of oversized line so the stream stays synchronized.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = r.ReadSlice('\n')
			}
			return nil, errLineTooLong
		}
		buf.Write(chunk)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf.Bytes(), err
		}
	}
}

func (s *Server) handleLine(ctx context.Context, line []byte, out io.Writer) {
	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil {
		_ = s.writeResponse(out, rpcResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcError{Code: -32700, Message: fmt.Sprintf("parse error: %v", err)},
		})
		return
	}

	isNotification := len(bytes.TrimSpace(req.ID)) == 0
	seq := uint64(0)
	if !isNotification {
		s.orderMu.Lock()
		seq = s.orderGiven
		s.orderGiven++
		s.orderMu.Unlock()
	}
	if req.JSONRPC != "2.0" {
		if !isNotification {
			_ = s.writeResponseOrdered(out, seq, rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32600, Message: "invalid jsonrpc version"},
			})
		}
		return
	}

	if len(bytes.TrimSpace(req.ID)) > 0 {
		var id any
		if err := json.Unmarshal(req.ID, &id); err != nil {
			id = nil
		}
		switch id.(type) {
		case map[string]any, []any:
			_ = s.writeResponseOrdered(out, seq, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "request id must be string, number, or null"}})
			return
		}
	}
	// Notifications do not expect responses, except cancellation which targets
	// an in-flight request by its canonical JSON id.
	if req.Method == "notifications/cancelled" {
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(req.Params, &p) == nil {
			s.cancelRequest(p.RequestID)
		}
		return
	}
	if strings.HasPrefix(req.Method, "notifications/") {
		return
	}
	if req.Method == "tools/call" {
		if isNotification {
			return
		}
		callCtx, cancel := context.WithCancel(ctx)
		key := string(req.ID)
		s.toolOrderMu.Lock()
		toolSeq := s.toolGiven
		s.toolGiven++
		s.toolOrderMu.Unlock()
		s.cancelMu.Lock()
		s.cancels[key] = cancel
		s.cancelMu.Unlock()
		s.reqWG.Add(1)
		go func() {
			defer s.reqWG.Done()
			defer cancel()
			defer func() { s.cancelMu.Lock(); delete(s.cancels, key); s.cancelMu.Unlock() }()
			s.toolOrderMu.Lock()
			for toolSeq != s.toolNext {
				s.toolOrderCond.Wait()
			}
			s.toolOrderMu.Unlock()
			res, e := s.handleToolCall(callCtx, req.Params)
			s.toolOrderMu.Lock()
			s.toolNext++
			s.toolOrderCond.Broadcast()
			s.toolOrderMu.Unlock()
			_ = s.writeResponseOrdered(out, seq, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: res, Error: e})
		}()
		return
	}

	var (
		res    any
		rpcErr *rpcError
	)

	switch req.Method {
	case "initialize":
		res, rpcErr = s.handleInitialize(req.Params)
	case "ping":
		res = map[string]any{}
	case "tools/list":
		res = map[string]any{"tools": s.tools}
	case "tools/call":
		res, rpcErr = s.handleToolCall(ctx, req.Params)
	case "resources/list":
		res = map[string]any{"resources": []any{}}
	case "prompts/list":
		res = map[string]any{"prompts": []any{}}
	default:
		rpcErr = &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}
	}

	if isNotification {
		return
	}
	_ = s.writeResponseOrdered(out, seq, rpcResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result:  res,
		Error:   rpcErr,
	})
}

func (s *Server) cancelRequest(id json.RawMessage) {
	s.cancelMu.Lock()
	defer s.cancelMu.Unlock()
	if c := s.cancels[string(id)]; c != nil {
		c()
	}
}

func (s *Server) cancelAll() {
	s.cancelMu.Lock()
	defer s.cancelMu.Unlock()
	for _, cancel := range s.cancels {
		cancel()
	}
}

func (s *Server) writeResponseOrdered(out io.Writer, seq uint64, resp rpcResponse) error {
	s.orderMu.Lock()
	for seq != s.orderNext {
		s.orderCond.Wait()
	}
	s.orderNext++
	s.orderCond.Broadcast()
	s.orderMu.Unlock()
	return s.writeResponse(out, resp)
}

func (s *Server) handleInitialize(raw json.RawMessage) (any, *rpcError) {
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
		ClientInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"clientInfo"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, &rpcError{Code: -32602, Message: fmt.Sprintf("invalid initialize params: %v", err)}
		}
	}

	proto := defaultProtocolVersion
	if supportedProtocolVersions[params.ProtocolVersion] {
		proto = params.ProtocolVersion
	}

	if name := strings.TrimSpace(params.ClientInfo.Name); name != "" {
		client := name
		if v := strings.TrimSpace(params.ClientInfo.Version); v != "" {
			client = name + "/" + v
		}
		s.mu.Lock()
		s.clientName = client
		s.mu.Unlock()
	}

	return map[string]any{
		"protocolVersion": proto,
		"capabilities": map[string]any{
			"tools": map[string]any{
				"listChanged": false,
			},
		},
		"serverInfo": map[string]any{
			"name":    "suox",
			"version": s.version,
		},
		"instructions": "SuoX MCP attaches to a running SuoX GUI window on this machine. All file and workspace operations respect the user's Agent policy, per-site opt-in, path prefix rules, and interactive approval dialogs. SSH shell execution and automatic host-key trusting are intentionally unavailable.",
	}, nil
}

func (s *Server) handleToolCall(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &rpcError{Code: -32602, Message: fmt.Sprintf("invalid tools/call params: %v", err)}
	}
	toolName := strings.TrimSpace(params.Name)
	if toolName == "" {
		return nil, &rpcError{Code: -32602, Message: "tool name is required"}
	}
	if _, ok := s.toolSet[toolName]; !ok {
		return formatToolError(agent.NewError(agent.CodeInvalidRequest, fmt.Sprintf("unknown or unsupported tool %q", toolName), false, nil)), nil
	}
	if _, ok := s.toolSet[toolName]; ok {
		for _, td := range s.tools {
			if td.Name == toolName {
				if msg := validateSchema(td.InputSchema, params.Arguments); msg != "" {
					return nil, &rpcError{Code: -32602, Message: msg}
				}
				break
			}
		}
	}

	var windowExtract struct {
		WindowID string `json:"window_id"`
	}
	if len(params.Arguments) > 0 {
		_ = json.Unmarshal(params.Arguments, &windowExtract)
	}

	s.mu.Lock()
	clientName := s.clientName
	s.mu.Unlock()

	if s.invoker == nil {
		return formatToolError(agent.NewError(agent.CodeInternalError, "mcp invoker is not configured", false, nil)), nil
	}

	resp := s.invoker(ctx, agent.ToolCallRequest{
		ClientName: clientName,
		Tool:       toolName,
		WindowID:   windowExtract.WindowID,
		Args:       params.Arguments,
	})
	if !resp.OK {
		aerr := resp.Error
		if aerr == nil {
			aerr = agent.NewError(agent.CodeInternalError, "tool call failed", false, nil)
		}
		return formatToolError(aerr), nil
	}

	encoded, err := json.Marshal(resp.Result)
	if err != nil {
		return formatToolError(agent.NewError(agent.CodeInternalError, err.Error(), false, nil)), nil
	}
	return callToolResult{
		Content: []textContent{{Type: "text", Text: string(encoded)}},
		IsError: false,
	}, nil
}

func validateSchema(schema map[string]any, raw json.RawMessage) string {
	var obj map[string]json.RawMessage
	if len(raw) == 0 {
		obj = map[string]json.RawMessage{}
	} else if json.Unmarshal(raw, &obj) != nil {
		return "arguments must be a JSON object"
	}
	props, _ := schema["properties"].(map[string]any)
	for k := range obj {
		if _, ok := props[k]; !ok {
			return fmt.Sprintf("unknown argument %q", k)
		}
	}
	if req, ok := schema["required"].([]string); ok {
		for _, k := range req {
			if _, exists := obj[k]; !exists {
				return fmt.Sprintf("missing required argument %q", k)
			}
		}
	}
	return ""
}

func formatToolError(aerr *agent.Error) callToolResult {
	envelope := map[string]any{
		"ok":    false,
		"error": aerr,
	}
	b, _ := json.Marshal(envelope)
	return callToolResult{
		Content: []textContent{{Type: "text", Text: string(b)}},
		IsError: true,
	}
}

func (s *Server) writeResponse(out io.Writer, resp rpcResponse) error {
	b, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = out.Write(b)
	return err
}
