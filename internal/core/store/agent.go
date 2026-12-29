package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
)

type AgentTier string

const (
	AgentTierReadOnly     AgentTier = "read_only"
	AgentTierReadTransfer AgentTier = "read_transfer"
	AgentTierFullApproval AgentTier = "full_approval"
)

func ValidAgentTier(t AgentTier) bool {
	switch t {
	case AgentTierReadOnly, AgentTierReadTransfer, AgentTierFullApproval:
		return true
	default:
		return false
	}
}

type AgentSettings struct {
	Enabled        bool      `json:"enabled"`
	Tier           AgentTier `json:"tier"`
	KillGeneration int64     `json:"killGeneration"`
	PinnedWindowID string    `json:"pinnedWindowId,omitempty"`
	AllowLocal     bool      `json:"allowLocal"`
	UpdatedAt      int64     `json:"updatedAt"`
}

type AgentPathRule struct {
	ID         string `json:"id"`
	EndpointID string `json:"endpointId"`
	PathPrefix string `json:"pathPrefix"`
	OpMask     string `json:"opMask"` // "r" or "rw"
	Enabled    bool   `json:"enabled"`
	CreatedAt  int64  `json:"createdAt"`
	UpdatedAt  int64  `json:"updatedAt"`
}

type AgentApproval struct {
	ID             string `json:"id"`
	Requester      string `json:"requester"`
	ToolName       string `json:"toolName"`
	TargetWindowID string `json:"targetWindowId"`
	EndpointID     string `json:"endpointId"`
	PathSummary    string `json:"pathSummary"`
	SummaryJSON    string `json:"summaryJson"`
	RiskLevel      string `json:"riskLevel"`
	Status         string `json:"status"`   // pending, approved, denied, timeout, killed
	Decision       string `json:"decision"` // approve_once, approve_session, deny
	DeadlineAt     int64  `json:"deadlineAt"`
	CreatedAt      int64  `json:"createdAt"`
	ResolvedAt     int64  `json:"resolvedAt"`
}

type AgentAuditEntry struct {
	ID           string `json:"id"`
	TS           int64  `json:"ts"`
	ClientName   string `json:"clientName"`
	ToolName     string `json:"toolName"`
	EndpointID   string `json:"endpointId"`
	PathSummary  string `json:"pathSummary"`
	ArgsHash     string `json:"argsHash"`
	PolicyResult string `json:"policyResult"`
	ApprovalID   string `json:"approvalId,omitempty"`
	Outcome      string `json:"outcome"`
	ErrorCode    string `json:"errorCode,omitempty"`
	DurationMs   int64  `json:"durationMs"`
}

func defaultAgentSettings() AgentSettings {
	return AgentSettings{
		Enabled:    false,
		Tier:       AgentTierReadOnly,
		AllowLocal: true,
	}
}

func (d *DB) GetAgentSettings() (AgentSettings, error) {
	var (
		s          AgentSettings
		enabled    int
		allowLocal int
		tier       string
	)
	err := d.sql.QueryRow(`
		SELECT enabled, tier, kill_generation, pinned_window_id, allow_local, updated_at
		FROM agent_settings WHERE id = 1`,
	).Scan(&enabled, &tier, &s.KillGeneration, &s.PinnedWindowID, &allowLocal, &s.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultAgentSettings(), nil
	}
	if err != nil {
		return AgentSettings{}, err
	}
	s.Enabled = enabled != 0
	s.AllowLocal = allowLocal != 0
	s.Tier = AgentTier(tier)
	if !ValidAgentTier(s.Tier) {
		s.Tier = AgentTierReadOnly
	}
	return s, nil
}

func (d *DB) SaveAgentSettings(s AgentSettings) (AgentSettings, error) {
	if !ValidAgentTier(s.Tier) {
		return AgentSettings{}, fmt.Errorf("invalid agent tier %q", s.Tier)
	}
	cur, err := d.GetAgentSettings()
	if err != nil {
		return AgentSettings{}, err
	}
	if s.KillGeneration < cur.KillGeneration {
		s.KillGeneration = cur.KillGeneration
	}
	s.UpdatedAt = time.Now().Unix()

	_, err = d.sql.Exec(`
		INSERT INTO agent_settings (id, enabled, tier, kill_generation, pinned_window_id, allow_local, updated_at)
		VALUES (1, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			tier = excluded.tier,
			kill_generation = excluded.kill_generation,
			pinned_window_id = excluded.pinned_window_id,
			allow_local = excluded.allow_local,
			updated_at = excluded.updated_at`,
		boolToInt(s.Enabled), string(s.Tier), s.KillGeneration,
		strings.TrimSpace(s.PinnedWindowID), boolToInt(s.AllowLocal), s.UpdatedAt,
	)
	if err != nil {
		return AgentSettings{}, err
	}
	return s, nil
}

// TriggerAgentKillSwitch atomically disables Agent access, increments kill_generation,
// and marks all pending approval records as killed.
func (d *DB) TriggerAgentKillSwitch() (AgentSettings, error) {
	now := time.Now().Unix()
	tx, err := d.sql.Begin()
	if err != nil {
		return AgentSettings{}, err
	}
	defer tx.Rollback()

	cur := defaultAgentSettings()
	var enabled, allowLocal int
	var tier string
	err = tx.QueryRow(`SELECT enabled, tier, kill_generation, pinned_window_id, allow_local, updated_at FROM agent_settings WHERE id = 1`).
		Scan(&enabled, &tier, &cur.KillGeneration, &cur.PinnedWindowID, &allowLocal, &cur.UpdatedAt)
	if err == nil {
		cur.AllowLocal = allowLocal != 0
		if ValidAgentTier(AgentTier(tier)) {
			cur.Tier = AgentTier(tier)
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return AgentSettings{}, err
	}

	cur.Enabled = false
	cur.KillGeneration++
	cur.UpdatedAt = now

	if _, err := tx.Exec(`
		INSERT INTO agent_settings (id, enabled, tier, kill_generation, pinned_window_id, allow_local, updated_at)
		VALUES (1, 0, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = 0,
			kill_generation = excluded.kill_generation,
			updated_at = excluded.updated_at`,
		string(cur.Tier), cur.KillGeneration, cur.PinnedWindowID, boolToInt(cur.AllowLocal), cur.UpdatedAt,
	); err != nil {
		return AgentSettings{}, err
	}
	if _, err := tx.Exec(`UPDATE agent_approvals SET status = 'killed', decision = 'deny', resolved_at = ? WHERE status = 'pending'`, now); err != nil {
		return AgentSettings{}, err
	}
	if err := tx.Commit(); err != nil {
		return AgentSettings{}, err
	}
	return cur, nil
}

func normalizeRulePrefix(prefix string) (string, error) {
	p := strings.TrimSpace(prefix)
	if p == "" || strings.ContainsRune(p, '\x00') {
		return "", errors.New("path prefix cannot be empty")
	}
	cleaned := path.Clean(strings.ReplaceAll(p, "\\", "/"))
	if !strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("path prefix %q must be absolute", prefix)
	}
	return cleaned, nil
}

func (d *DB) ListAgentPathRules(endpointID string) ([]AgentPathRule, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(endpointID) != "" {
		rows, err = d.sql.Query(`
			SELECT id, endpoint_id, path_prefix, op_mask, enabled, created_at, updated_at
			FROM agent_path_rules WHERE endpoint_id = ? ORDER BY path_prefix ASC`, endpointID)
	} else {
		rows, err = d.sql.Query(`
			SELECT id, endpoint_id, path_prefix, op_mask, enabled, created_at, updated_at
			FROM agent_path_rules ORDER BY endpoint_id ASC, path_prefix ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	rules := make([]AgentPathRule, 0)
	for rows.Next() {
		var r AgentPathRule
		var enabled int
		if err := rows.Scan(&r.ID, &r.EndpointID, &r.PathPrefix, &r.OpMask, &enabled, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Enabled = enabled != 0
		rules = append(rules, r)
	}
	return rules, rows.Err()
}

func (d *DB) UpsertAgentPathRule(r AgentPathRule) (AgentPathRule, error) {
	r.EndpointID = strings.TrimSpace(r.EndpointID)
	if r.EndpointID == "" {
		return AgentPathRule{}, errors.New("endpointId is required")
	}
	cleanPrefix, err := normalizeRulePrefix(r.PathPrefix)
	if err != nil {
		return AgentPathRule{}, err
	}
	r.PathPrefix = cleanPrefix
	if r.OpMask != "r" && r.OpMask != "rw" {
		r.OpMask = "rw"
	}
	now := time.Now().Unix()
	if r.ID == "" {
		r.ID = uuid.NewString()
		r.CreatedAt = now
	}
	r.UpdatedAt = now

	_, err = d.sql.Exec(`
		INSERT INTO agent_path_rules (id, endpoint_id, path_prefix, op_mask, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			endpoint_id = excluded.endpoint_id,
			path_prefix = excluded.path_prefix,
			op_mask = excluded.op_mask,
			enabled = excluded.enabled,
			updated_at = excluded.updated_at`,
		r.ID, r.EndpointID, r.PathPrefix, r.OpMask, boolToInt(r.Enabled), r.CreatedAt, r.UpdatedAt,
	)
	if err != nil {
		return AgentPathRule{}, err
	}
	return r, nil
}

func (d *DB) DeleteAgentPathRule(id string) error {
	_, err := d.sql.Exec(`DELETE FROM agent_path_rules WHERE id = ?`, id)
	return err
}

func (d *DB) InsertAgentApproval(a AgentApproval) error {
	if a.ID == "" {
		a.ID = "appr-" + uuid.NewString()
	}
	if a.CreatedAt == 0 {
		a.CreatedAt = time.Now().Unix()
	}
	if a.Status == "" {
		a.Status = "pending"
	}
	_, err := d.sql.Exec(`
		INSERT INTO agent_approvals (
			id, requester, tool_name, target_window_id, endpoint_id, path_summary,
			summary_json, risk_level, status, decision, deadline_at, created_at, resolved_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.Requester, a.ToolName, a.TargetWindowID, a.EndpointID, a.PathSummary,
		a.SummaryJSON, a.RiskLevel, a.Status, a.Decision, a.DeadlineAt, a.CreatedAt, a.ResolvedAt,
	)
	return err
}

func (d *DB) ResolveAgentApproval(id, status, decision string) error {
	now := time.Now().Unix()
	_, err := d.sql.Exec(`
		UPDATE agent_approvals
		SET status = ?, decision = ?, resolved_at = ?
		WHERE id = ? AND status = 'pending'`,
		status, decision, now, id,
	)
	return err
}

func (d *DB) AppendAgentAudit(e AgentAuditEntry) error {
	if e.ID == "" {
		e.ID = "aud-" + uuid.NewString()
	}
	if e.TS == 0 {
		e.TS = time.Now().Unix()
	}
	_, err := d.sql.Exec(`
		INSERT INTO agent_audit_log (
			id, ts, client_name, tool_name, endpoint_id, path_summary,
			args_hash, policy_result, approval_id, outcome, error_code, duration_ms
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.TS, e.ClientName, e.ToolName, e.EndpointID, e.PathSummary,
		e.ArgsHash, e.PolicyResult, e.ApprovalID, e.Outcome, e.ErrorCode, e.DurationMs,
	)
	return err
}

func (d *DB) ListAgentAudit(limit int) ([]AgentAuditEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := d.sql.Query(`
		SELECT id, ts, client_name, tool_name, endpoint_id, path_summary,
		       args_hash, policy_result, approval_id, outcome, error_code, duration_ms
		FROM agent_audit_log ORDER BY ts DESC, rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]AgentAuditEntry, 0)
	for rows.Next() {
		var e AgentAuditEntry
		if err := rows.Scan(
			&e.ID, &e.TS, &e.ClientName, &e.ToolName, &e.EndpointID, &e.PathSummary,
			&e.ArgsHash, &e.PolicyResult, &e.ApprovalID, &e.Outcome, &e.ErrorCode, &e.DurationMs,
		); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
