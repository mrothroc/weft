//go:build darwin || linux

package cli_singleshot

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

const acceptanceSkipMessage = "AC not evaluated. No eligible file paths were named and no behavioral check ran. Workspace changes were confirmed."

func TestCLISingleShotAcceptanceNotEvaluated(t *testing.T) {
	for _, scenario := range []struct {
		name, outcome                string
		taskless, verification, flat bool
		exit                         int
	}{
		{name: "task_backed", outcome: "completed", verification: true},
		{name: "taskless_workflow", outcome: "completed", taskless: true, verification: true},
		{name: "acceptance_only", outcome: "escalated", exit: 3},
		{name: "taskless_flat", outcome: "completed", taskless: true, flat: true},
	} {
		for _, format := range []string{"text", "json"} {
			t.Run(scenario.name+"/"+format, func(t *testing.T) {
				f := newSingleShotFixture(t, !scenario.flat)
				if scenario.verification {
					workflow := strings.Replace(singleShotWorkflow, "gates: {acceptance_check: {}}", ` - {transition: {from: work_b, to: done}, gate: verification, auto: true}
gates: {acceptance_check: {}, verification: {}}
verification: {commands: [[test, -s, result.txt]]}`, 1)
					singleShotWrite(t, filepath.Join(f.root, ".weft", "process.yaml"), workflow, 0600)
					singleShotGit(t, f.root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qam", "verify the fixture result")
				}
				args := f.dispatchArgs()
				if scenario.taskless {
					args = append(append(args[:2:2], args[3:]...), "--prompt", "Record the fixture result")
				} else {
					f.must(t, "tasks", "update", "--task-id", f.task, "--update-fields",
						`{"acceptance_criteria":"strutil.Reverse reverses by rune. TestReverse covers multi-byte inputs. go test ./... exits 0."}`)
				}
				out, stderr, code := f.run(t, append(args, "--output-format", format)...)
				if code != scenario.exit {
					t.Fatalf("dispatch exit=%d want %d:\n%s\n%s", code, scenario.exit, out, stderr)
				}
				edges := []string{"work_a->work_b", "work_b->done"}
				if scenario.flat {
					edges = nil
				}
				if format == "text" {
					singleShotTerminal(t, out, scenario.exit, scenario.outcome)
					if scenario.exit == 0 && !strings.Contains(out, "result=validated ") {
						t.Errorf("completed dispatch omitted the retained result:\n%s", out)
					}
					if scenario.exit == 3 && (!strings.Contains(out, "NO_EVALUATED_GATE_PASS") || !strings.Contains(out, "verification.commands")) {
						t.Errorf("escalation omitted the completion requirement:\n%s", out)
					}
					assertAcceptanceDiagnosticText(t, out, edges)
				} else {
					assertAcceptanceDiagnosticJSON(t, out, scenario.outcome, scenario.exit, edges)
				}
				if !scenario.taskless {
					assertAcceptanceAudit(t, f, scenario.verification)
				}
			})
		}
	}
}

func assertAcceptanceDiagnosticText(t *testing.T, out string, edges []string) {
	t.Helper()
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "gate_diagnostic=") {
			lines = append(lines, line)
		}
	}
	if len(lines) != len(edges) {
		t.Errorf("want %d final text gate diagnostics, got %d:\n%s", len(edges), len(lines), out)
		return
	}
	for i, edge := range edges {
		want := fmt.Sprintf(`gate_diagnostic="acceptance_check" provider="weft-local" edge=%q evaluation_attempt=1 gate_outcome=not_applicable passed=false evaluated_pass=false policy_action=continue message=%q`, edge, acceptanceSkipMessage)
		if lines[i] != want {
			t.Errorf("final text diagnostic %d = %q, want %q", i, lines[i], want)
		}
	}
}

func assertAcceptanceDiagnosticJSON(t *testing.T, out, outcome string, exit int, edges []string) {
	t.Helper()
	var result struct {
		Outcome         string          `json:"outcome"`
		ExitCode        int             `json:"exit_code"`
		Result          json.RawMessage `json:"result_reference"`
		GateDiagnostics []struct {
			GateName      string `json:"gate_name"`
			FromState     string `json:"from_state"`
			ToState       string `json:"to_state"`
			Attempt       int    `json:"attempt"`
			Outcome       string `json:"outcome"`
			Passed        *bool  `json:"passed"`
			EvaluatedPass *bool  `json:"evaluated_pass"`
			PolicyAction  string `json:"policy_action"`
			Message       string `json:"message"`
			Provider      string `json:"provider"`
		} `json:"gate_diagnostics"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("want one final JSON object: %v\n%s", err, out)
	}
	if result.Outcome != outcome || result.ExitCode != exit || (exit == 0 && len(result.Result) == 0) {
		t.Errorf("unexpected terminal JSON:\n%s", out)
	}
	if len(result.GateDiagnostics) != len(edges) || (len(edges) == 0 && result.GateDiagnostics != nil) {
		t.Errorf("want %d final JSON gate diagnostics (omitted if empty):\n%s", len(edges), out)
		return
	}
	for i, diagnostic := range result.GateDiagnostics {
		if diagnostic.GateName != "acceptance_check" || diagnostic.FromState+"->"+diagnostic.ToState != edges[i] ||
			diagnostic.Attempt != 1 || diagnostic.Outcome != "not_applicable" || diagnostic.Passed == nil || *diagnostic.Passed ||
			diagnostic.EvaluatedPass == nil || *diagnostic.EvaluatedPass || diagnostic.PolicyAction != "continue" ||
			diagnostic.Message != acceptanceSkipMessage || diagnostic.Provider != "weft-local" {
			t.Errorf("incorrect final JSON gate diagnostic %d:\n%s", i, out)
		}
	}
}

func assertAcceptanceAudit(t *testing.T, f *singleShotFixture, wantVerification bool) {
	t.Helper()
	history := f.object(t, "tasks", "list_gate_evaluations", "--task-id", f.task)
	rows, ok := history["gate_evaluations"].([]any)
	if !ok {
		t.Fatalf("missing gate evaluation history: %v", history)
	}
	var acceptance, verification int
	for _, item := range rows {
		row, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("invalid audit row: %v", item)
		}
		switch row["gate_name"] {
		case "acceptance_check":
			acceptance++
			if _, exists := row["evaluated_pass"]; exists || row["outcome"] != "not_applicable" || row["passed"] != false ||
				row["policy_action"] != "continue" || row["gate_reason"] != acceptanceSkipMessage {
				t.Errorf("want non-passing acceptance audit, got %v", row)
			}
		case "verification":
			verification++
			if row["outcome"] != "passed" || row["evaluated_pass"] != true {
				t.Errorf("verification did not supply the evaluated pass: %v", row)
			}
		}
	}
	want := 0
	if wantVerification {
		want = 1
	}
	if acceptance != 2 || verification != want {
		t.Errorf("unexpected audit counts: acceptance=%d verification=%d", acceptance, verification)
	}
}
