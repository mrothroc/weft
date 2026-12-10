// Tests for worker registry provenance enrichment.
//
// worker action=list view=registry returns the executor pool view. When a
// ProvenanceReporter is wired, the response also includes
// active_work_sessions + policy_owner so operators monitoring
// daemon health see outstanding work sessions (drives stalled-agent
// detection).

package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/provenance"
)

// daemonProvenanceReporter is a tiny stub for worker registry tests.
type daemonProvenanceReporter struct {
	owner       string
	rows        []provenance.ProvenanceStatus
	err         error
	calledRepo  string
	calledCount int
}

func (s *daemonProvenanceReporter) ActiveProvenance(_ context.Context, repoRoot string) ([]provenance.ProvenanceStatus, error) {
	s.calledRepo = repoRoot
	s.calledCount++
	if s.err != nil {
		return nil, s.err
	}
	return s.rows, nil
}

func (s *daemonProvenanceReporter) PolicyOwner() string { return s.owner }

func TestWorkerRegistry_NoReporter_BackCompat(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	tool := mcp.NewWorkerToolWithDeps(reg, mcp.DaemonToolDeps{}, nil)
	// No provenance reporter dependency — pre-enrichment behavior.

	result := callDaemonTool(t, tool, map[string]any{"action": "list", "view": "registry"})
	if result.IsError {
		t.Fatalf("status errored: %s", daemonResultText(t, result))
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// baseline fields still present.
	if _, ok := out["executors"]; !ok {
		t.Errorf("executors missing: %v", out)
	}
	// provenance enrichment fields absent.
	if _, ok := out["active_work_sessions"]; ok {
		t.Errorf("active_work_sessions present without reporter: %v", out["active_work_sessions"])
	}
	if _, ok := out["policy_owner"]; ok {
		t.Errorf("policy_owner present without reporter")
	}
	if _, ok := out["provenance_error"]; ok {
		t.Errorf("provenance_error present without reporter")
	}
}

func TestWorkerRegistry_WithReporter_IncludesActiveSessions(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	rep := &daemonProvenanceReporter{
		owner: "weft-local",
		rows: []provenance.ProvenanceStatus{
			{
				ActiveSessionID: "sess-1",
				TaskID:          "task-1",
				AgentID:         "agent-1",
				BaselineSHA:     "abc",
				PrimerStatus:    provenance.PrimerStatusOK,
				PolicyOwner:     "weft-local",
			},
		},
	}
	tool := mcp.NewWorkerToolWithDeps(reg, mcp.DaemonToolDeps{
		ProjectRoot:        "/daemon/project",
		ProvenanceReporter: rep,
	}, nil)

	result := callDaemonTool(t, tool, map[string]any{"action": "list", "view": "registry"})
	if result.IsError {
		t.Fatalf("status errored: %s", daemonResultText(t, result))
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	rows, ok := out["active_work_sessions"].([]any)
	if !ok {
		t.Fatalf("active_work_sessions = %T, want array", out["active_work_sessions"])
	}
	if len(rows) != 1 {
		t.Fatalf("active_work_sessions length = %d, want 1", len(rows))
	}
	row := rows[0].(map[string]any)
	if row["active_session_id"] != "sess-1" {
		t.Errorf("row.active_session_id = %v", row["active_session_id"])
	}
	if out["policy_owner"] != "weft-local" {
		t.Errorf("policy_owner = %v", out["policy_owner"])
	}
	// Daemon scopes by its own projectRoot.
	if rep.calledRepo != "/daemon/project" {
		t.Errorf("reporter called with repoRoot=%q, want /daemon/project", rep.calledRepo)
	}
}

func TestWorkerRegistry_WithReporter_ErrorNonFatal(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	rep := &daemonProvenanceReporter{
		owner: "weft-local",
		err:   errors.New("storage offline"),
	}
	tool := mcp.NewWorkerToolWithDeps(reg, mcp.DaemonToolDeps{
		ProvenanceReporter: rep,
	}, nil)

	result := callDaemonTool(t, tool, map[string]any{"action": "list", "view": "registry"})
	if result.IsError {
		t.Fatalf("status should not error when reporter fails: %s", daemonResultText(t, result))
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out["provenance_error"] == nil || out["provenance_error"] == "" {
		t.Errorf("provenance_error missing: %v", out)
	}
	// Owner still surfaces so operator knows which plugin's reporter failed.
	if out["policy_owner"] != "weft-local" {
		t.Errorf("policy_owner = %v", out["policy_owner"])
	}
	// Executor pool still rendered (status is non-fatal).
	if _, ok := out["executors"]; !ok {
		t.Errorf("executors missing after reporter error")
	}
}
