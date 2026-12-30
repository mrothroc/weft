//go:build unix

package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// The gate marker detects entry even if the runner never persists a verdict.
// Both endings commit the same edit and exit zero.
func TestEnvironmentProblemAfterCommitSettlement(t *testing.T) {
	for _, placement := range []string{"adhoc", "pool"} {
		for _, ending := range []string{"report", "summary"} {
			t.Run(placement+"/"+ending, func(t *testing.T) {
				report := ending == "report"
				dir := t.TempDir()
				marker := filepath.Join(dir, "gate-entered")
				heads := filepath.Join(dir, "heads")
				workflow := strings.Replace(environmentProblemWorkflow, "executor_action: execute", "executor_action: implement", 1) + fmt.Sprintf(`gates: {verification: {}}
gate_bindings:
 - {transition: {from: working, to: delivered}, gate: verification, auto: true}
verification:
  commands:
   - [/usr/bin/touch, %q]
   - [/usr/bin/grep, -qx, delivered, answer.txt]
`, marker)
				message := "Sandbox denied loopback binding"
				if report {
					message = "ENVIRONMENT_PROBLEM/v1 other " + message
				}
				script := fmt.Sprintf(`#!/bin/sh
set -eu
cat >/dev/null
base=$(git rev-parse HEAD)
printf 'delivered\n' > answer.txt
git add answer.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm 'fixture change'
test "$(git rev-parse HEAD^)" = "$base"
test "$(git show HEAD:answer.txt)" = delivered
git rev-parse HEAD >> '%s'
thread=fixture
message='%s'
`, heads, message) + e2eutil.NativeCodexStream("message", "thread") + "\n"
				f := e2eutil.NewPublicationWorkspaceWithEngines(t, true, workflow, "", e2eutil.WorkerConfigYAML(), map[string]string{"codex": script}, "WEFT_BUNDLED_PLUGIN_CACHE="+t.TempDir())
				runID := dispatchSettlement(t, f, placement, report)
				data, err := os.ReadFile(heads)
				if err != nil || len(strings.Fields(string(data))) != 1 {
					t.Fatalf("want one committed head, got %q: %v", data, err)
				}
				t.Logf("run=%s task=%s head=%s", runID, f.Task, strings.TrimSpace(string(data)))
				rows, err := e2eutil.ReadGateEvaluationsMCP(f.Env.MCP, f.Task)
				if err != nil {
					t.Fatal(err)
				}
				_, entered := os.Stat(marker)
				inbox := environmentProblemInboxFor(t, f)
				if len(inbox.Escalations) != 0 {
					t.Fatalf("unexpected escalation: %+v", inbox)
				}
				if report {
					inspection := environmentProblemInspect(t, f, runID)
					if !os.IsNotExist(entered) || len(rows) != 0 {
						t.Fatalf("verification reached: marker=%v rows=%+v", entered, rows)
					}
					if inspection.Terminal == nil || inspection.Terminal.Kind != "fail" || (placement == "adhoc" && !inspection.TerminalConfirmed) {
						t.Fatalf("expected blocked failure: %+v", inspection)
					}
					if f.TaskObject()["status"] != "blocked" || f.TerminalReason("blocked") == "" {
						t.Fatalf("missing blocked task history: %+v", f.History())
					}
					p := inspection.EnvironmentProblem
					if p == nil || p.Kind != "other" || p.RunID != runID || p.TaskID != f.Task || len(inbox.EnvironmentProblems) != 1 || inbox.EnvironmentProblems[0].RunID != runID {
						t.Fatalf("missing environment record: %+v %+v", p, inbox)
					}
					return
				}
				if entered != nil || len(rows) != 1 || rows[0].GateName != "verification" || rows[0].EvaluatedPass == nil || !*rows[0].EvaluatedPass {
					t.Fatalf("control did not pass verification: marker=%v rows=%+v", entered, rows)
				}
				if len(inbox.EnvironmentProblems) != 0 {
					t.Fatalf("summary created an environment report: %+v", inbox)
				}
				if placement == "pool" {
					// run inspect only sees prepared failures and escalations in
					// pool run state. The task provider records successful delivery.
					if f.TaskObject()["status"] != "delivered" || f.TerminalReason("delivered") == "" {
						t.Fatalf("missing pool delivery: %+v", f.History())
					}
					return
				}
				inspection := environmentProblemInspect(t, f, runID)
				if !inspection.TerminalConfirmed || inspection.Terminal == nil || inspection.Terminal.Kind != "complete" || inspection.EnvironmentProblem != nil {
					t.Fatalf("control settlement: %+v", inspection)
				}
			})
		}
	}
}

func dispatchSettlement(t *testing.T, f *e2eutil.PublicationFixture, placement string, report bool) string {
	t.Helper()
	if placement == "pool" {
		f.Dispatch()
		runID := poolRunID(t, f.Env, f.Task)
		f.WaitSettled()
		return runID
	}
	f.Task = f.Env.CreateTask(t, f.Project, "commit fixture result", "Change answer.txt and commit the result.")
	out, err := f.CLI("tasks", "dispatch", f.Task, "--placement", "adhoc", "--executor", "codex", "--root", f.Env.Root, "--output-format", "json")
	var result struct {
		RunID    string `json:"run_id"`
		Outcome  string `json:"outcome"`
		ExitCode int    `json:"exit_code"`
		Reason   string `json:"reason_code"`
	}
	if json.Unmarshal(out, &result) != nil || result.RunID == "" {
		t.Fatalf("missing dispatch result: %s %v", out, err)
	}
	if report {
		if err == nil || result.Outcome != "environment_problem" || result.ExitCode != 5 || result.Reason != "ENVIRONMENT_PROBLEM" {
			t.Fatalf("expected environment failure: %s %v", out, err)
		}
	} else if err != nil || result.Outcome != "completed" {
		t.Fatalf("control dispatch: %s %v", out, err)
	}
	return result.RunID
}
