package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"suox/internal/core/store"
)

const (
	MaxPendingApprovals    = 32
	DefaultApprovalTimeout = 120 * time.Second
)

// ApprovalDecision values returned by the GUI approval dialog.
const (
	DecisionApproveOnce    = "approve_once"
	DecisionApproveSession = "approve_session"
	DecisionDeny           = "deny"
)

// ApprovalPrompt is pushed to the target GUI window to ask the user for confirmation.
type ApprovalPrompt struct {
	ID             string         `json:"id"`
	Requester      string         `json:"requester"`
	ToolName       string         `json:"toolName"`
	TargetWindowID string         `json:"targetWindowId"`
	EndpointID     string         `json:"endpointId"`
	PathSummary    string         `json:"pathSummary"`
	RiskLevel      string         `json:"riskLevel"`
	OpClass        OpClass        `json:"opClass,omitempty"`
	Details        map[string]any `json:"details,omitempty"`
	DeadlineUnix   int64          `json:"deadlineUnix"`
}

type approvalWaiter struct {
	prompt ApprovalPrompt
	ch     chan string
}

// ApprovalManager coordinates bounded, fail-closed Human-in-the-Loop approvals.
type ApprovalManager struct {
	db      *store.DB
	timeout time.Duration
	present func(ctx context.Context, targetWindowID string, prompt ApprovalPrompt) error

	mu             sync.Mutex
	pending        map[string]*approvalWaiter
	sessionGrants  map[string]int64 // key -> killGeneration when granted
	killGeneration int64
}

func NewApprovalManager(
	db *store.DB,
	present func(ctx context.Context, targetWindowID string, prompt ApprovalPrompt) error,
) *ApprovalManager {
	return &ApprovalManager{
		db:            db,
		timeout:       DefaultApprovalTimeout,
		present:       present,
		pending:       make(map[string]*approvalWaiter),
		sessionGrants: make(map[string]int64),
	}
}

func (m *ApprovalManager) SetTimeout(d time.Duration) {
	if d > 0 {
		m.timeout = d
	}
}

func sessionKey(prompt ApprovalPrompt) string {
	details, _ := json.Marshal(prompt.Details)
	return strings.Join([]string{prompt.Requester, prompt.ToolName, string(prompt.OpClass), prompt.EndpointID, prompt.PathSummary, prompt.RiskLevel, string(details)}, "\x00")
}

// Request blocks until the user approves/denies, the approval times out, the
// context is canceled, or the kill switch fires.
func (m *ApprovalManager) Request(
	ctx context.Context,
	killGeneration int64,
	prompt ApprovalPrompt,
) (approvalID string, err *Error) {
	key := sessionKey(prompt)

	m.mu.Lock()
	if killGeneration > m.killGeneration {
		m.killGeneration = killGeneration
		m.sessionGrants = make(map[string]int64)
	}
	if grantedGen, ok := m.sessionGrants[key]; ok && grantedGen == killGeneration {
		m.mu.Unlock()
		return "session_grant", nil
	}
	if len(m.pending) >= MaxPendingApprovals {
		m.mu.Unlock()
		return "", NewError(CodeApprovalQueueFull, "too many pending Agent approval prompts", true, nil)
	}

	if prompt.ID == "" {
		prompt.ID = "appr-" + uuid.NewString()
	}
	deadline := time.Now().Add(m.timeout)
	prompt.DeadlineUnix = deadline.Unix()

	waiter := &approvalWaiter{
		prompt: prompt,
		ch:     make(chan string, 1),
	}
	m.pending[prompt.ID] = waiter
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.pending, prompt.ID)
		m.mu.Unlock()
	}()

	if m.db != nil {
		rawDetails, _ := json.Marshal(prompt.Details)
		_ = m.db.InsertAgentApproval(store.AgentApproval{
			ID:             prompt.ID,
			Requester:      prompt.Requester,
			ToolName:       prompt.ToolName,
			TargetWindowID: prompt.TargetWindowID,
			EndpointID:     prompt.EndpointID,
			PathSummary:    prompt.PathSummary,
			SummaryJSON:    string(rawDetails),
			RiskLevel:      prompt.RiskLevel,
			Status:         "pending",
			DeadlineAt:     prompt.DeadlineUnix,
		})
	}

	if m.present == nil {
		if m.db != nil {
			_ = m.db.ResolveAgentApproval(prompt.ID, "denied", DecisionDeny)
		}
		return prompt.ID, NewError(CodeWindowUnavailable, "no GUI available to display approval prompt", false, nil)
	}
	if perr := m.present(ctx, prompt.TargetWindowID, prompt); perr != nil {
		if m.db != nil {
			_ = m.db.ResolveAgentApproval(prompt.ID, "denied", DecisionDeny)
		}
		return prompt.ID, NewError(CodeWindowUnavailable, fmt.Sprintf("failed to present approval dialog: %v", perr), false, nil)
	}

	timer := time.NewTimer(m.timeout)
	defer timer.Stop()

	select {
	case decision := <-waiter.ch:
		switch decision {
		case DecisionApproveOnce:
			if m.db != nil {
				_ = m.db.ResolveAgentApproval(prompt.ID, "approved", decision)
			}
			return prompt.ID, nil
		case DecisionApproveSession:
			m.mu.Lock()
			if m.killGeneration == killGeneration {
				m.sessionGrants[key] = killGeneration
			}
			m.mu.Unlock()
			if m.db != nil {
				_ = m.db.ResolveAgentApproval(prompt.ID, "approved", decision)
			}
			return prompt.ID, nil
		case "killed":
			if m.db != nil {
				_ = m.db.ResolveAgentApproval(prompt.ID, "killed", DecisionDeny)
			}
			return prompt.ID, NewError(CodeKilled, "Agent operation canceled by Kill Switch", false, nil)
		default:
			if m.db != nil {
				_ = m.db.ResolveAgentApproval(prompt.ID, "denied", DecisionDeny)
			}
			return prompt.ID, NewError(CodeApprovalDenied, "user denied Agent action", false, map[string]any{"approvalId": prompt.ID})
		}
	case <-timer.C:
		if m.db != nil {
			_ = m.db.ResolveAgentApproval(prompt.ID, "timeout", DecisionDeny)
		}
		return prompt.ID, NewError(CodeApprovalTimeout, "approval request timed out", true, map[string]any{"approvalId": prompt.ID})
	case <-ctx.Done():
		if m.db != nil {
			_ = m.db.ResolveAgentApproval(prompt.ID, "denied", DecisionDeny)
		}
		return prompt.ID, NewError(CodeApprovalDenied, "approval request canceled", false, map[string]any{"approvalId": prompt.ID})
	}
}

// Resolve submits a user decision for a pending approval prompt.
func (m *ApprovalManager) Resolve(approvalID, decision string) bool {
	m.mu.Lock()
	w, ok := m.pending[approvalID]
	m.mu.Unlock()
	if !ok {
		return false
	}
	select {
	case w.ch <- decision:
		return true
	default:
		return false
	}
}

// ListPending returns currently open approval prompts.
func (m *ApprovalManager) ListPending() []ApprovalPrompt {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ApprovalPrompt, 0, len(m.pending))
	for _, w := range m.pending {
		out = append(out, w.prompt)
	}
	return out
}

// KillAll denies all pending prompts and clears session grants for the new kill generation.
func (m *ApprovalManager) KillAll(newGeneration int64) {
	m.mu.Lock()
	m.killGeneration = newGeneration
	m.sessionGrants = make(map[string]int64)
	waiters := make([]*approvalWaiter, 0, len(m.pending))
	for _, w := range m.pending {
		waiters = append(waiters, w)
	}
	m.mu.Unlock()

	for _, w := range waiters {
		select {
		case w.ch <- "killed":
		default:
		}
	}
}

// FailWindow rejects any pending approval bound to a GUI window that disconnected.
func (m *ApprovalManager) FailWindow(windowID string) {
	m.mu.Lock()
	var affected []*approvalWaiter
	for _, w := range m.pending {
		if w.prompt.TargetWindowID == windowID {
			affected = append(affected, w)
		}
	}
	m.mu.Unlock()

	for _, w := range affected {
		select {
		case w.ch <- DecisionDeny:
		default:
		}
	}
}
