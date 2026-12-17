package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/storepaths"
)

func codeReviewGateEvent(t *testing.T, record executor.GateEvaluationRecord) executor.EventReceipt {
	t.Helper()
	payload, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return executor.EventReceipt{Accepted: true, Event: &executor.RunEvent{
		Kind: "gate_evaluation", Payload: payload,
	}}
}

func completedCodeReviewFixture(t *testing.T, record executor.GateEvaluationRecord) dispatch.DispatchOutcome {
	t.Helper()
	result := dispatchCompletedFixture()
	result.Observation.Events = []executor.EventReceipt{codeReviewGateEvent(t, record)}
	return result
}

func waivedCodeReviewRecord() executor.GateEvaluationRecord {
	return executor.GateEvaluationRecord{
		SchemaVersion: 1, EvaluationID: "eval-code-review", GateName: "code_review",
		FromState: "in_progress", ToState: "completed", Attempt: 1,
		Outcome: executor.GateEvaluationOutcomeUnavailable, PolicyAction: "pass",
		UnavailabilityClass: gate.UnavailabilityUnresolved,
		UnavailableReason:   "provider_unavailable", Provider: "",
	}
}

func TestDispatchOutcomeSaysCompletedWithoutCodeReview(t *testing.T) {
	result := completedCodeReviewFixture(t, waivedCodeReviewRecord())
	var text bytes.Buffer
	if err := renderDispatchOutcome(&text, result, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"completed without code review", "code_review_status=not_performed", "outcome=completed exit_code=0"} {
		if !strings.Contains(text.String(), want) {
			t.Fatalf("text outcome missing %q:\n%s", want, text.String())
		}
	}
	// The phrase belongs to the single terminal outcome line, not only a
	// separate diagnostic line.
	_, line, ok := strings.Cut(text.String(), "\noutcome=")
	if !ok || !strings.Contains(line, "completed without code review") || !strings.Contains(line, "code_review_status=not_performed") {
		t.Fatalf("terminal outcome line omitted code review status:\n%s", text.String())
	}

	var jsonOut bytes.Buffer
	if err := renderDispatchJSON(&jsonOut, result, nil); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Outcome          string `json:"outcome"`
		CodeReviewStatus string `json:"code_review_status"`
	}
	if err := json.Unmarshal(jsonOut.Bytes(), &payload); err != nil {
		t.Fatalf("decode JSON %q: %v", jsonOut.String(), err)
	}
	if payload.Outcome != "completed" || payload.CodeReviewStatus != "not_performed" {
		t.Fatalf("json outcome=(%q, %q), want completed/not_performed: %s", payload.Outcome, payload.CodeReviewStatus, jsonOut.String())
	}
}

func TestDispatchOutcomeWithCodeReviewVerdictCarriesNoNotice(t *testing.T) {
	record := executor.GateEvaluationRecord{
		SchemaVersion: 1, EvaluationID: "eval-code-review", GateName: "code_review",
		Outcome: executor.GateEvaluationOutcomePassed, PolicyAction: "none",
		Provider: "fixture-review", Passed: true,
	}
	result := completedCodeReviewFixture(t, record)
	var text bytes.Buffer
	if err := renderDispatchOutcome(&text, result, nil); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"completed without code review", "code_review_status"} {
		if strings.Contains(text.String(), forbidden) {
			t.Fatalf("verdict outcome carried %q:\n%s", forbidden, text.String())
		}
	}
	var jsonOut bytes.Buffer
	if err := renderDispatchJSON(&jsonOut, result, nil); err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(jsonOut.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if _, ok := payload["code_review_status"]; ok {
		t.Fatalf("verdict JSON carried code_review_status: %s", jsonOut.String())
	}
}

func TestRunInspectShowsCodeReviewNotPerformed(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, storepaths.DirName)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, storepaths.DaemonDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE adhoc_operations (operation_id TEXT, run_id TEXT, attempt INTEGER, kind TEXT, state TEXT, payload BLOB)"); err != nil {
		t.Fatal(err)
	}
	gateOp, err := adhoclease.NewOperation("gate_evaluation", waivedCodeReviewRecord())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO adhoc_operations VALUES
		('op-complete','fixture',1,'complete','confirmed','{}'),
		('op-gate','fixture',1,'gate_evaluation','confirmed',?)`, gateOp.Payload); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := inspectFixture(t, root)
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		Terminal         *runInspectionTerminal `json:"terminal"`
		CodeReviewStatus string                 `json:"code_review_status"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if report.Terminal == nil || report.Terminal.Kind != "complete" || report.CodeReviewStatus != "not_performed" {
		t.Fatalf("run inspect missing code_review_status=not_performed: %s", out)
	}
}

func TestRunInspectCodeReviewVerdictCarriesNoNotice(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, storepaths.DirName)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, storepaths.DaemonDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE adhoc_operations (operation_id TEXT, run_id TEXT, attempt INTEGER, kind TEXT, state TEXT, payload BLOB)"); err != nil {
		t.Fatal(err)
	}
	gateOp, err := adhoclease.NewOperation("gate_evaluation", executor.GateEvaluationRecord{
		SchemaVersion: 1, EvaluationID: "eval-code-review", GateName: "code_review",
		Outcome: executor.GateEvaluationOutcomePassed, PolicyAction: "none", Provider: "fixture-review",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO adhoc_operations VALUES
		('op-complete','fixture',1,'complete','confirmed','{}'),
		('op-gate','fixture',1,'gate_evaluation','confirmed',?)`, gateOp.Payload); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := inspectFixture(t, root)
	if err != nil {
		t.Fatal(err)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if _, ok := report["code_review_status"]; ok {
		t.Fatalf("verdict run inspect carried code_review_status: %s", out)
	}
}
