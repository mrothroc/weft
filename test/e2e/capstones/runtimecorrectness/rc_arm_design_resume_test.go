//go:build darwin || linux

package runtimecorrectness

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// rcArmDesignResumeRejection pins release item 7280: a design-stage review
// rejection that arrives after the reviewer has published an approval must end
// as a handled terminal gate_refused. The pre-fix runtime routed the rejection
// through the ordinary rerun path, re-selected the original publication and read
// a revision the approval had superseded, so the exact-revision fence refused
// the stale read and the run ended as infrastructure_error /
// ARTIFACT_REVISION_CONFLICT with no recorded verdict.
//
// The fixture is the shared orchestration evaluated-refusal scenario: the
// reviewer engine publishes a real approval, then the project-local review
// plugin rejects the already-approved revision. The assertion order puts the
// exit code first so a red on the pre-fix binary names the bug's own symptom.
func rcArmDesignResumeRejection(t *testing.T, binary string) {
	f := newRCAdhoc(t, binary, e2eutil.OrchestrationEvaluatedRefusalWorkflow())
	e2eutil.InstallRejectingReviewPlugin(t, f.root)

	result := f.dispatch(t)
	t.Logf("design-resume refusal dispatch exit=%d\nstdout:\n%s\nstderr:\n%s", result.code, rcExcerpt(result.out), rcExcerpt(result.stderr))

	// (1) CLI exit 1: the handled refusal. The bug's symptom is exit 2 with an
	// infrastructure_error terminal; this assertion is deliberately first.
	if result.code != 1 {
		t.Fatalf("design-resume rejection CLI exit=%d want 1 (handled gate_refused, not infrastructure_error)\nstdout:\n%s\nstderr:\n%s",
			result.code, rcExcerpt(result.out), rcExcerpt(result.stderr))
	}

	// (2) Terminal outcome gate_refused.
	terminal := rcTerminal(t, result.out)
	if got := terminal.get("outcome"); got != "gate_refused" {
		t.Fatalf("terminal outcome=%q want gate_refused: %s", got, terminal.raw)
	}
	if got := terminal.get("exit_code"); got != "1" {
		t.Errorf("terminal exit_code=%q want 1", got)
	}

	// (3) The bug's vocabulary must be absent from the user boundary.
	for _, forbidden := range []string{"infrastructure_error", "ARTIFACT_REVISION_CONFLICT"} {
		if strings.Contains(result.out, forbidden) || strings.Contains(result.stderr, forbidden) {
			t.Errorf("handled rejection surfaced %s:\nstdout:\n%s\nstderr:\n%s", forbidden, rcExcerpt(result.out), rcExcerpt(result.stderr))
		}
	}

	// (4) The rejected gate and its finding are present in the durable audit,
	// read back through the CLI.
	rows := rcGateEvaluations(t, f)
	if len(rows) != 1 {
		t.Fatalf("want exactly one gate evaluation, got %d: %+v", len(rows), rows)
	}
	row := rows[0]
	if row.GateName != "design_review" || row.Outcome != "rejected" || row.Passed || row.PolicyAction != "fail" ||
		row.FromState != "design_ready" || row.ToState != "design_resume" {
		t.Fatalf("rejected gate record is wrong: %+v", row)
	}
	wantFinding := "Explain how the author verifies the approved revision"
	if len(row.Violations) != 1 || row.Violations[0].Type != "fixture" || row.Violations[0].Severity != "HIGH" || row.Violations[0].Description != wantFinding {
		t.Fatalf("rejected gate findings are wrong: %+v", row.Violations)
	}

	// (5) No further artifact operation: only the two completed author/reviewer
	// visits exist, and the run recorded exactly the five pre-rejection artifact
	// intents, all confirmed.
	rcAssertNoFurtherArtifactOperation(t, f, terminal.get("run"))
}

func rcGateEvaluations(t *testing.T, f *rcAdhoc) []e2eutil.GateEvaluation {
	t.Helper()
	raw := f.run(t, "tasks", "list_gate_evaluations", "--task-id", f.task)
	var page struct {
		Rows []e2eutil.GateEvaluation `json:"gate_evaluations"`
	}
	e2eutil.DecodeJSON(t, raw, &page)
	return page.Rows
}

func rcAssertNoFurtherArtifactOperation(t *testing.T, f *rcAdhoc, runID string) {
	t.Helper()
	if runID == "" {
		t.Fatalf("terminal record carried no run id")
	}
	db := e2eutil.OpenCapstoneDB(t, f.daemonDB)

	var raw []byte
	if err := db.QueryRowContext(t.Context(), "SELECT state_json FROM run_states WHERE run_id=?", runID).Scan(&raw); err != nil {
		t.Fatalf("read run state for %s: %v", runID, err)
	}
	var state executor.RunState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("decode run state: %v", err)
	}
	if len(state.StageVisits) != 2 ||
		state.StageVisits[0].Stage != "needs_design" || state.StageVisits[0].Status != "complete" ||
		state.StageVisits[1].Stage != "design_ready" || state.StageVisits[1].Status != "complete" {
		t.Fatalf("expected only the completed author and reviewer visits, got %+v", state.StageVisits)
	}

	rows, err := db.QueryContext(t.Context(),
		"SELECT state, payload FROM adhoc_operations WHERE run_id=? AND kind='artifact'", runID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	want := map[string]bool{
		"needs_design/prepare": true,
		"needs_design/publish": true,
		"design_ready/read":    true,
		"design_ready/prepare": true,
		"design_ready/publish": true,
	}
	for rows.Next() {
		var disposition string
		var journal []byte
		if err := rows.Scan(&disposition, &journal); err != nil {
			t.Fatal(err)
		}
		var payload struct {
			Value daemonproto.AdhocEffectOperation
		}
		if err := json.Unmarshal(journal, &payload); err != nil {
			t.Fatal(err)
		}
		command, err := daemonproto.DecodeTaskAdhocCommand(payload.Value.Command)
		if err != nil || command.Artifact == nil {
			t.Fatalf("artifact intent payload: %v", err)
		}
		op := command.Artifact.Binding.Stage + "/" + command.Artifact.Phase
		if !want[op] || disposition != "confirmed" {
			t.Errorf("unexpected artifact intent %s disposition=%s", op, disposition)
		}
		delete(want, op)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(want) != 0 {
		t.Errorf("missing confirmed artifact intents: %v", want)
	}
}
