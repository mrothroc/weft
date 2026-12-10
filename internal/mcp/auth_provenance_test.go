// Tests for AuthTool's provenance enrichment.
//
// These tests verify the AuthTool.handleStatus surface returns:
//   - no provenance key when no reporter is wired (back-compat)
//   - provenance []ProvenanceStatus rows when a reporter is wired
//   - top-level primer_status mirror when exactly one active session
//   - policy_owner mirror when a reporter is wired
//   - provenance_error field (non-fatal) when the reporter returns an error
//   - diagnostics.provenance when verbose=true
//
// Reporter is invoked with the AuthTool's projectRoot so the daemon-wide
// scope matches the operator's current project.

package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/provenance"
)

// stubProvenanceReporter is a minimal ProvenanceReporter for AuthTool tests.
// Records the repoRoot the AuthTool called with so tests can assert
// scoping.
type stubProvenanceReporter struct {
	owner       string
	rows        []provenance.ProvenanceStatus
	err         error
	calledRepo  string
	calledCount int
}

func (s *stubProvenanceReporter) ActiveProvenance(_ context.Context, repoRoot string) ([]provenance.ProvenanceStatus, error) {
	s.calledRepo = repoRoot
	s.calledCount++
	if s.err != nil {
		return nil, s.err
	}
	return s.rows, nil
}

func (s *stubProvenanceReporter) PolicyOwner() string { return s.owner }

// resolvedWithRoot is testResolved with a configurable ProjectRoot so the
// scoping assertion is observable.
func resolvedWithRoot(t *testing.T, mode, root string) *config.ResolvedConfig {
	t.Helper()
	r := testResolved(mode)
	if root != "" {
		r.Scope = config.ScopeProject
		r.ProjectRoot = root
		r.ConfigPath = root + "/.weft/config.json"
	}
	return r
}

func TestAuthTool_Status_NoReporter_BackCompat(t *testing.T) {
	tool := mcp.NewAuthTool(nil, "", resolvedWithRoot(t, "basic", "/my/repo"))
	// No SetProvenanceReporter call.
	status := authStatusMap(t, callAuthTool(t, tool, map[string]any{"action": "status"}))
	if _, ok := status["provenance"]; ok {
		t.Errorf("provenance key present when no reporter wired: %v", status["provenance"])
	}
	if _, ok := status["primer_status"]; ok {
		t.Errorf("primer_status mirror present when no reporter: %v", status["primer_status"])
	}
	if _, ok := status["policy_owner"]; ok {
		t.Errorf("policy_owner present when no reporter: %v", status["policy_owner"])
	}
	if _, ok := status["provenance_error"]; ok {
		t.Errorf("provenance_error present when no reporter: %v", status["provenance_error"])
	}
}

func TestAuthTool_Status_OneSessionOK_TopLevelMirrors(t *testing.T) {
	rep := &stubProvenanceReporter{
		owner: "weft-local",
		rows: []provenance.ProvenanceStatus{
			{
				ActiveSessionID: "sess-abc",
				TaskID:          "task-1",
				AgentID:         "agent-1",
				BaselineSHA:     "deadbeef",
				StartedAt:       "2026-05-31T12:00:00Z",
				PrimerStatus:    provenance.PrimerStatusOK,
				PolicyOwner:     "weft-local",
			},
		},
	}
	tool := mcp.NewAuthTool(nil, "", resolvedWithRoot(t, "basic", "/my/repo"))
	tool.SetProvenanceReporter(rep)

	status := authStatusMap(t, callAuthTool(t, tool, map[string]any{"action": "status"}))

	provArr, ok := status["provenance"].([]any)
	if !ok {
		t.Fatalf("provenance = %T, want []any", status["provenance"])
	}
	if len(provArr) != 1 {
		t.Fatalf("provenance length = %d, want 1", len(provArr))
	}
	row := provArr[0].(map[string]any)
	if row["active_session_id"] != "sess-abc" {
		t.Errorf("row.active_session_id = %v, want sess-abc", row["active_session_id"])
	}
	// Top-level mirrors (single-active-session quick-scan).
	if status["primer_status"] != provenance.PrimerStatusOK {
		t.Errorf("top-level primer_status = %v, want %q", status["primer_status"], provenance.PrimerStatusOK)
	}
	if status["policy_owner"] != "weft-local" {
		t.Errorf("top-level policy_owner = %v, want weft-local", status["policy_owner"])
	}
	// Reporter scoped to projectRoot.
	if rep.calledRepo != "/my/repo" {
		t.Errorf("reporter called with repoRoot=%q, want /my/repo", rep.calledRepo)
	}
}

func TestAuthTool_Status_Missing_NextActionPresent(t *testing.T) {
	rep := &stubProvenanceReporter{
		owner: "weft-local",
		rows: []provenance.ProvenanceStatus{
			{
				ActiveSessionID:    "sess-missing",
				TaskID:             "task-2",
				PrimerStatus:       provenance.PrimerStatusMissing,
				PrimerStatusDetail: "task requires approved design",
				PolicyOwner:        "weft-local",
				NextAction:         "create an approved design and begin-work to attach it before completing",
			},
		},
	}
	tool := mcp.NewAuthTool(nil, "", resolvedWithRoot(t, "basic", "/repo"))
	tool.SetProvenanceReporter(rep)

	status := authStatusMap(t, callAuthTool(t, tool, map[string]any{"action": "status"}))
	if status["primer_status"] != provenance.PrimerStatusMissing {
		t.Fatalf("primer_status = %v, want %q", status["primer_status"], provenance.PrimerStatusMissing)
	}
	provArr := status["provenance"].([]any)
	row := provArr[0].(map[string]any)
	if row["next_action"] == nil || row["next_action"] == "" {
		t.Errorf("next_action empty for primer_status=missing")
	}
	if row["primer_status_detail"] != "task requires approved design" {
		t.Errorf("primer_status_detail = %v", row["primer_status_detail"])
	}
}

func TestAuthTool_Status_NoActiveSessions_UniformRow(t *testing.T) {
	rep := &stubProvenanceReporter{
		owner: "weft-local",
		rows: []provenance.ProvenanceStatus{
			{
				PrimerStatus: provenance.PrimerStatusNoActiveSession,
				PolicyOwner:  "weft-local",
			},
		},
	}
	tool := mcp.NewAuthTool(nil, "", resolvedWithRoot(t, "basic", "/repo"))
	tool.SetProvenanceReporter(rep)

	status := authStatusMap(t, callAuthTool(t, tool, map[string]any{"action": "status"}))
	provArr := status["provenance"].([]any)
	if len(provArr) != 1 {
		t.Fatalf("provenance length = %d, want 1 synthetic no_active_session row", len(provArr))
	}
	if status["primer_status"] != provenance.PrimerStatusNoActiveSession {
		t.Errorf("top-level primer_status = %v, want %q", status["primer_status"], provenance.PrimerStatusNoActiveSession)
	}
}

func TestAuthTool_Status_MultipleSessions_NoTopLevelMirror(t *testing.T) {
	// Two active sessions => top-level primer_status mirror is ambiguous
	// (each row may have a different status). The mirror is OMITTED;
	// operators must read the provenance array.
	rep := &stubProvenanceReporter{
		owner: "weft-local",
		rows: []provenance.ProvenanceStatus{
			{ActiveSessionID: "s1", PrimerStatus: provenance.PrimerStatusOK, PolicyOwner: "weft-local"},
			{ActiveSessionID: "s2", PrimerStatus: provenance.PrimerStatusMissing, PolicyOwner: "weft-local"},
		},
	}
	tool := mcp.NewAuthTool(nil, "", resolvedWithRoot(t, "basic", "/repo"))
	tool.SetProvenanceReporter(rep)

	status := authStatusMap(t, callAuthTool(t, tool, map[string]any{"action": "status"}))
	if _, ok := status["primer_status"]; ok {
		t.Errorf("top-level primer_status set with multiple sessions: %v", status["primer_status"])
	}
	if status["policy_owner"] != "weft-local" {
		// policy_owner is the reporter's owner, not a per-row field —
		// it's safe to mirror even with multiple sessions.
		t.Errorf("top-level policy_owner = %v, want weft-local", status["policy_owner"])
	}
}

func TestAuthTool_Status_ReporterError_NonFatal(t *testing.T) {
	rep := &stubProvenanceReporter{
		owner: "weft-local",
		err:   errors.New("storage outage: connection refused"),
	}
	tool := mcp.NewAuthTool(nil, "", resolvedWithRoot(t, "basic", "/repo"))
	tool.SetProvenanceReporter(rep)

	result := callAuthTool(t, tool, map[string]any{"action": "status"})
	if result.IsError {
		t.Fatalf("status should not error when reporter fails (non-fatal); got: %s", authResultText(t, result))
	}
	status := authStatusMap(t, result)
	provErr, ok := status["provenance_error"].(string)
	if !ok {
		t.Fatalf("provenance_error missing: %v", status)
	}
	if provErr == "" {
		t.Errorf("provenance_error empty")
	}
	// The error message must NOT leak as a top-level error result; the
	// status payload still includes config_mode etc.
	if status["config_mode"] != "basic" {
		t.Errorf("base status fields missing after reporter error: %v", status)
	}
}

func TestAuthTool_Status_Verbose_DiagnosticsIncludesProvenance(t *testing.T) {
	rep := &stubProvenanceReporter{
		owner: "weft-local",
		rows: []provenance.ProvenanceStatus{
			{ActiveSessionID: "s1", PrimerStatus: provenance.PrimerStatusOK, PolicyOwner: "weft-local"},
		},
	}
	tool := mcp.NewAuthTool(nil, "", resolvedWithRoot(t, "basic", "/repo"))
	tool.SetProvenanceReporter(rep)

	status := authStatusMap(t, callAuthTool(t, tool, map[string]any{"action": "status", "verbose": true}))
	diag, ok := status["diagnostics"].(map[string]any)
	if !ok {
		t.Fatalf("diagnostics missing: %v", status)
	}
	provArr, ok := diag["provenance"].([]any)
	if !ok {
		t.Fatalf("diagnostics.provenance missing: %v", diag)
	}
	if len(provArr) != 1 {
		t.Fatalf("diagnostics.provenance length = %d, want 1", len(provArr))
	}
	row := provArr[0].(map[string]any)
	if row["primer_status"] != provenance.PrimerStatusOK {
		t.Errorf("diagnostics.provenance[0].primer_status = %v", row["primer_status"])
	}
}

// TestAuthTool_Status_ReporterCalledOnceEvenWithVerbose ensures the
// reporter is not invoked twice (once for top-level "provenance", once
// for "diagnostics.provenance"). One call per status is the contract;
// double-calling would double-cost storage queries and could expose
// non-deterministic snapshot differences.
func TestAuthTool_Status_ReporterCalledOnceEvenWithVerbose(t *testing.T) {
	rep := &stubProvenanceReporter{
		owner: "weft-local",
		rows: []provenance.ProvenanceStatus{
			{ActiveSessionID: "s1", PrimerStatus: provenance.PrimerStatusOK, PolicyOwner: "weft-local"},
		},
	}
	tool := mcp.NewAuthTool(nil, "", resolvedWithRoot(t, "basic", "/repo"))
	tool.SetProvenanceReporter(rep)

	_ = authStatusMap(t, callAuthTool(t, tool, map[string]any{"action": "status", "verbose": true}))
	if rep.calledCount != 1 {
		t.Errorf("reporter called %d times, want exactly 1 per status call", rep.calledCount)
	}
}

// Smoke-test that the JSON output really is byte-for-byte free of
// "design" in field-name positions, even when the reporter populates
// rich values.
func TestAuthTool_Status_OutputNeverContainsDesignFieldKey(t *testing.T) {
	rep := &stubProvenanceReporter{
		owner: "weft-local",
		rows: []provenance.ProvenanceStatus{
			{
				ActiveSessionID:    "s1",
				PrimerStatus:       provenance.PrimerStatusMissing,
				PrimerStatusDetail: "task requires approved design",
				PolicyOwner:        "weft-local",
				NextAction:         "create an approved design",
			},
		},
	}
	tool := mcp.NewAuthTool(nil, "", resolvedWithRoot(t, "basic", "/repo"))
	tool.SetProvenanceReporter(rep)

	result := callAuthTool(t, tool, map[string]any{"action": "status"})
	raw := authResultText(t, result)
	// Re-marshal in a normalized form to scan for `"...design":` patterns.
	var roundtrip map[string]any
	if err := json.Unmarshal([]byte(raw), &roundtrip); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	scanForDesignKeys(t, roundtrip, "")
}

// scanForDesignKeys recursively walks a JSON-decoded structure and fails
// the test if any map KEY contains "design" (case-insensitive). VALUES
// may contain "design" — they're plugin-supplied. The path argument is
// kept for diagnostic output when a hit fires.
func scanForDesignKeys(t *testing.T, v any, path string) {
	t.Helper()
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			lower := k
			for i := range lower {
				if lower[i] >= 'A' && lower[i] <= 'Z' {
					// Build lowercase comparison string only when needed.
					b := []byte(lower)
					for j := i; j < len(b); j++ {
						if b[j] >= 'A' && b[j] <= 'Z' {
							b[j] += 32
						}
					}
					lower = string(b)
					break
				}
			}
			if containsSubstring(lower, "design") {
				t.Errorf("JSON key %q at %q contains 'design' — violates domain-neutral invariant", k, path)
			}
			scanForDesignKeys(t, child, path+"."+k)
		}
	case []any:
		for i, child := range x {
			scanForDesignKeys(t, child, path+"[]")
			_ = i
		}
	}
}

func containsSubstring(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
