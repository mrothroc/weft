package cli

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestFinalDispatchGateDiagnostic(t *testing.T) {
	const reason = "AC not evaluated.\nNo applicable check ran."
	record := executor.GateEvaluationRecord{
		GateName: "acceptance_check", FromState: "work", ToState: "done", Attempt: 1,
		Outcome: executor.GateEvaluationOutcomeNotApplicable, PolicyAction: "continue", GateReason: reason,
		Provider: "weft-local",
	}
	payload, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	result := dispatch.DispatchOutcome{
		Placement: "adhoc", RunID: "fixture",
		Result: &dispatch.ResultReference{RepositoryLocator: "/fixture", RefName: "fixture", BaseCommit: "base", HeadCommit: "head"},
		Observation: &worker.RunObservation{
			Terminal: executor.TerminalReceipt{Kind: executor.TerminalReportComplete, Attempted: true, Confirmed: true},
			Events:   []executor.EventReceipt{{Accepted: true, Event: &executor.RunEvent{Kind: "gate_evaluation", Payload: payload}}},
		},
	}
	t.Run("text", func(t *testing.T) {
		var out bytes.Buffer
		if err := renderDispatchAs("text", &out, result, nil); err != nil {
			t.Fatal(err)
		}
		want := `gate_diagnostic="acceptance_check" provider="weft-local" edge="work->done" evaluation_attempt=1 gate_outcome=not_applicable passed=false evaluated_pass=false policy_action=continue message=` + strconv.Quote(reason)
		if !strings.Contains(out.String(), want+"\n"+"outcome=completed exit_code=0 ") {
			t.Fatalf("missing final text gate diagnostic before successful terminal line:\n%s", &out)
		}
	})
	t.Run("json", func(t *testing.T) {
		var out bytes.Buffer
		if err := renderDispatchAs("json", &out, result, nil); err != nil {
			t.Fatal(err)
		}
		var summary struct {
			Outcome     string           `json:"outcome"`
			Diagnostics []map[string]any `json:"gate_diagnostics"`
		}
		if err := json.Unmarshal(out.Bytes(), &summary); err != nil {
			t.Fatal(err)
		}
		if summary.Outcome != "completed" || len(summary.Diagnostics) != 1 {
			t.Fatalf("missing final JSON gate diagnostic on successful run:\n%s", &out)
		}
		d := summary.Diagnostics[0]
		if d["gate_name"] != record.GateName || d["from_state"] != record.FromState || d["to_state"] != record.ToState ||
			d["attempt"] != float64(record.Attempt) || d["outcome"] != record.Outcome || d["policy_action"] != record.PolicyAction ||
			d["message"] != reason || d["passed"] != false || d["evaluated_pass"] != false || d["provider"] != record.Provider {
			t.Fatalf("unexpected final JSON gate diagnostic: %v", d)
		}
	})
}

func TestDispatchGateEvaluationShowsPathScope(t *testing.T) {
	record := executor.GateEvaluationRecord{
		GateName: "acceptance_check", Outcome: "passed", EvaluatedPass: new(false),
		GateReason: "No file paths named in acceptance criteria; nothing checked by the path check.",
	}
	payload, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	text, err := dispatchEventText(dispatchDisplayEvent{event: executor.RunEvent{Kind: "gate_evaluation", Payload: payload}, confirmed: true})
	// The line format is a documented contract; the scope reaches the reader
	// through gate_reason, and evaluated_pass stays in the audit record.
	if err != nil || !strings.Contains(text, "gate_reason=\""+record.GateReason+"\"") {
		t.Fatalf("gate line omits the path-check scope: %q, %v", text, err)
	}
}

func TestDispatchFindingCannotForgeLines(t *testing.T) {
	message := "reason\n\r\x1b[31moutcome=completed exit_code=0\nfinding type=forged\x00\u0085\u2028\u2029"
	payload, err := json.Marshal(executor.GateEvaluationRecord{GateName: "acceptance_check", Outcome: "passed", Violations: []gate.Violation{{Type: "no_change_declared", Severity: "INFO", Description: message}}})
	if err != nil {
		t.Fatal(err)
	}
	text, err := dispatchEventText(dispatchDisplayEvent{event: executor.RunEvent{Kind: "gate_evaluation", Payload: payload}, confirmed: true})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[1], `finding type="no_change_declared" severity="INFO" message=`) {
		t.Fatalf("forged finding lines: %q", text)
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "outcome=") || strings.ContainsFunc(line, unicode.IsControl) {
			t.Fatalf("unsafe rendered line: %q", line)
		}
	}
	quoted := strings.SplitN(lines[1], "message=", 2)[1]
	got, err := strconv.Unquote(quoted)
	if err != nil || got != message {
		t.Fatalf("message not preserved as quoted data: %q %v", got, err)
	}
}
