package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestAgentSettingsRulesApprovalsAndAudit(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "suox.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	// Defaults are disabled + read_only.
	s, err := db.GetAgentSettings()
	if err != nil {
		t.Fatalf("GetAgentSettings: %v", err)
	}
	if s.Enabled || s.Tier != AgentTierReadOnly || s.KillGeneration != 0 {
		t.Fatalf("unexpected default agent settings: %+v", s)
	}

	// Save enabled + full_approval.
	s.Enabled = true
	s.Tier = AgentTierFullApproval
	s, err = db.SaveAgentSettings(s)
	if err != nil || !s.Enabled || s.Tier != AgentTierFullApproval {
		t.Fatalf("SaveAgentSettings failed: %+v err=%v", s, err)
	}

	// Site opt-in persists cleanly.
	site, err := db.UpsertSite(Site{
		Name:       "cluster-a",
		Host:       "10.0.0.1",
		Port:       22,
		Username:   "alice",
		AuthType:   AuthKey,
		AgentOptIn: true,
	})
	if err != nil {
		t.Fatalf("UpsertSite: %v", err)
	}
	gotSite, err := db.GetSite(site.ID)
	if err != nil || !gotSite.AgentOptIn {
		t.Fatalf("expected AgentOptIn=true, got %+v err=%v", gotSite, err)
	}

	// Path rules CRUD.
	rule, err := db.UpsertAgentPathRule(AgentPathRule{
		EndpointID: "sftp:" + site.ID,
		PathPrefix: "/data/exp/",
		OpMask:     "rw",
		Enabled:    true,
	})
	if err != nil || rule.PathPrefix != "/data/exp" {
		t.Fatalf("UpsertAgentPathRule: %+v err=%v", rule, err)
	}
	rules, err := db.ListAgentPathRules("sftp:" + site.ID)
	if err != nil || len(rules) != 1 {
		t.Fatalf("ListAgentPathRules: %+v err=%v", rules, err)
	}

	// Pending approval gets killed atomically by KillSwitch.
	if err := db.InsertAgentApproval(AgentApproval{
		ID:             "appr-1",
		Requester:      "codex",
		ToolName:       "remove",
		TargetWindowID: "win-1",
		EndpointID:     "local",
		PathSummary:    "/tmp/x",
		RiskLevel:      "high",
		Status:         "pending",
		DeadlineAt:     time.Now().Add(time.Minute).Unix(),
	}); err != nil {
		t.Fatalf("InsertAgentApproval: %v", err)
	}

	killed, err := db.TriggerAgentKillSwitch()
	if err != nil {
		t.Fatalf("TriggerAgentKillSwitch: %v", err)
	}
	if killed.Enabled || killed.KillGeneration != 1 {
		t.Fatalf("expected disabled + generation=1 after kill switch, got %+v", killed)
	}

	// Append-only audit log.
	if err := db.AppendAgentAudit(AgentAuditEntry{
		ClientName:   "codex",
		ToolName:     "list_dir",
		EndpointID:   "local",
		PathSummary:  "/tmp",
		ArgsHash:     "abc",
		PolicyResult: "allow",
		Outcome:      "ok",
		DurationMs:   12,
	}); err != nil {
		t.Fatalf("AppendAgentAudit: %v", err)
	}
	entries, err := db.ListAgentAudit(10)
	if err != nil || len(entries) != 1 || entries[0].ToolName != "list_dir" {
		t.Fatalf("ListAgentAudit: %+v err=%v", entries, err)
	}
}
