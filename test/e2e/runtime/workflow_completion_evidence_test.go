//go:build unix

package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

const evidenceFixtureWorkflow = `process: {name: completion-evidence}
initial: todo
states:
 - {name: todo, claimable: true, claim_target: claimed}
 - {name: claimed}
 - {name: in_progress, executor_action: implement}
 - {name: completed, terminal: true, terminal_kind: success}
 - {name: escalated, escalation_handler: escalated}
transitions:
 - {from: todo, to: [claimed]}
 - {from: claimed, to: [in_progress]}
 - {from: in_progress, to: [completed, escalated]}
gate_bindings:
 - {transition: {from: in_progress, to: completed}, gate: verification}
 - {transition: {from: in_progress, to: completed}, gate: code_review, allow_unresolved: "fixture has no review provider", on_unavailable: allow_if_unresolved}
gates: {verification: {}, code_review: {}}
`

const evidenceFixtureCommand = "\nverification:\n  commands: [[/bin/test, -s, probe.txt]]\n"

var evidenceGuidance = []string{
	"verification.commands",
	"(weft docs get --topic first-use-recipes)",
	strings.TrimPrefix(firstUseVerificationHeading, "### "),
}

func TestManagedWorkflowCompletionEvidence(t *testing.T) {
	for _, placement := range []string{"pool", "adhoc"} {
		for _, declared := range []bool{false, true} {
			name := "no_declared_checks"
			if declared {
				name = "declared_check_passes"
			}
			t.Run(placement+"/"+name, func(t *testing.T) {
				if placement == "pool" {
					runPoolCompletionEvidence(t, declared)
				} else {
					runAdhocCompletionEvidence(t, declared)
				}
			})
		}
	}
}

func evidenceFixtureEngine(t *testing.T, env *e2eutil.LocalWorkerEnv, body string) (name, witness string) {
	t.Helper()
	config, err := daemon.LoadConfig(env.Root)
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Executors) != 1 {
		t.Fatalf("want one fixture executor, got %d", len(config.Executors))
	}
	name = config.Executors[0].Name
	witness = filepath.Join(t.TempDir(), "turn-root")
	script := fmt.Sprintf("#!/bin/sh\nset -eu\ncat >/dev/null\npwd -P > %q\nprintf 'fixture output\\n' > probe.txt\n", witness) +
		body + "\nthread=fixture-evidence\nmessage=done\n" + e2eutil.NativeCodexStream("message", "thread") + "\n"
	var readiness []string
	switch config.Executors[0].Adapter {
	case "codex":
		readiness = []string{"login", "status"}
	case "claude":
		readiness = []string{"auth", "status"}
	}
	executortest.WriteFakeEngine(t, filepath.Join(env.Root, "bin", name), executortest.WithReadinessArgv(script, readiness...))
	return name, witness
}

func runPoolCompletionEvidence(t *testing.T, declared bool) {
	t.Helper()
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	body := ""
	if declared {
		// Verification reads commands from the workspace's tier-1 workflow.
		declaration := filepath.Join(t.TempDir(), "process.yaml")
		if err := os.WriteFile(declaration, []byte(evidenceFixtureWorkflow+evidenceFixtureCommand), 0600); err != nil {
			t.Fatal(err)
		}
		body = fmt.Sprintf("mkdir -p .weft\ncp %q .weft/process.yaml", declaration)
	}
	engine, witness := evidenceFixtureEngine(t, env, body)
	project := env.CreateProject(t, "completion evidence")
	e2eutil.ToolObject(t, env.MCP.CallTool("projects", map[string]any{"action": "update", "project_id": project, "process_name": "software-engineering"}))
	task := env.CreateTask(t, project, "check completion evidence", "Write the fixture output.")
	env.EnqueueTaskModel(t, task, engine, "fixture-model")
	var spec []byte
	if err := env.DB.QueryRow("SELECT task_spec FROM task_queue WHERE task_id=?", task).Scan(&spec); err != nil {
		t.Fatal(err)
	}
	var queued struct {
		Workflow struct {
			ProcessYAML string `json:"process_yaml"`
		} `json:"workflow"`
	}
	shipped, err := os.ReadFile(filepath.Join(e2eutil.FindRepoRoot(), "internal/plugin/bundled/staged/weft-local/workflows/software-engineering.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(spec, &queued); err != nil || queued.Workflow.ProcessYAML != string(shipped) {
		t.Fatalf("pool did not select the stock workflow: %v", err)
	}
	if declared {
		stderr, stop := env.StartWorkerForRetention(t)
		// Complete used to discard the unstored tmpdir probe. Delivery needs the generic artifact store handler follow-up.
		e2eutil.AssertTmpdirRunRetained(t, env.DB, env.Root, task, stderr, stop, "probe.txt", ".weft/process.yaml")
	} else {
		env.StartWorker(t)
		env.WaitForTask(t, task, func(row e2eutil.DBTask) bool {
			return row.Status == "completed" || row.Status == "escalated" || row.Status == "blocked"
		}, e2eutil.WorkerTerminalTimeout)
	}
	assertEvidenceEngineRan(t, witness, env.Root)
	rows := completionEvidenceRows(t, env, task, declared, true)
	assertEvidenceMarkers(t, rows, declared, true)
	if declared {
		return
	}
	if status := env.GetTask(t, task).Status; status != "escalated" {
		t.Fatalf("pool terminal status=%q want escalated after audited gate dispositions: %+v", status, rows)
	}
	env.WaitForQueueStatus(t, task, "failed", e2eutil.WorkerTerminalTimeout)
	assertCompletionHistory(t, env, task, "escalated")
	row := e2eutil.AFWaitEscalations(t, filepath.Join(env.Root, ".weft", "daemon.db"), task, 1)[0]
	var meta map[string]string
	if err := json.Unmarshal([]byte(row.Metadata), &meta); err != nil {
		t.Fatal(err)
	}
	if meta["reason"] != "NO_EVALUATED_GATE_PASS" {
		t.Fatalf("missing pool evidence reason: %+v", row)
	}
	for _, want := range evidenceGuidance {
		if !strings.Contains(row.Question, want) {
			t.Errorf("pool evidence question omits %q: %s", want, row.Question)
		}
	}
}

func runAdhocCompletionEvidence(t *testing.T, declared bool) {
	t.Helper()
	workflow := evidenceFixtureWorkflow
	if declared {
		workflow += evidenceFixtureCommand
	}
	fixture := e2eutil.NewPublicationWorkspace(t, true, workflow, "")
	engine, witness := evidenceFixtureEngine(t, fixture.Env, `git add -- probe.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm 'fixture output'`)
	task := fixture.Env.CreateTask(t, fixture.Project, "check completion evidence", "Commit the fixture output.")
	out, err := fixture.CLI("tasks", "dispatch", task, "--placement", "adhoc", "--executor", engine, "--model", "fixture-model", "--root", fixture.Env.Root)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("foreground result: %v\n%s", err, out)
		}
	})
	assertEvidenceEngineRan(t, witness, fixture.Env.Root)
	branches := strings.Fields(fixture.Git("for-each-ref", "--format=%(refname)", "refs/heads/weft/lease"))
	if len(branches) != 1 || fixture.Git("show", branches[0]+":probe.txt") != "fixture output" {
		t.Fatalf("ad hoc workspace did not retain the committed fixture output: %v", branches)
	}
	rows := completionEvidenceRows(t, fixture.Env, task, declared, false)
	outcome := "escalated"
	if declared {
		outcome = "completed"
		if err != nil || !strings.Contains(string(out), "result=validated") {
			t.Fatalf("passing command did not deliver a validated result: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "completed without code review") || !strings.Contains(string(out), "code_review_status=not_performed") {
			t.Fatalf("waived code_review did not disclose not_performed: %s", out)
		}
		// The task's gate records live in the plugin store, so inspect must take
		// the status from the run's published outcome.
		_, rest, _ := strings.Cut(string(out), "outcome=completed exit_code=0 run=\"")
		runID, _, _ := strings.Cut(rest, "\"")
		inspected, inspectErr := fixture.CLI("run", "inspect", "--run-id", runID, "--root", fixture.Env.Root)
		if inspectErr != nil || !strings.Contains(string(inspected), `"code_review_status":"not_performed"`) {
			t.Fatalf("run inspect %q did not disclose the missing review: %v\n%s", runID, inspectErr, inspected)
		}
	} else {
		if err == nil || !strings.Contains(string(out), "outcome=escalated exit_code=3") {
			t.Fatalf("ad hoc zero-evidence invocation did not escalate: %v\n%s", err, out)
		}
		for _, want := range append([]string{"NO_EVALUATED_GATE_PASS", "provider_terminal=confirmed"}, evidenceGuidance...) {
			if !strings.Contains(string(out), want) {
				t.Errorf("foreground report omits %q: %s", want, out)
			}
		}
	}
	assertEvidenceMarkers(t, rows, declared, false)
	fixture.Task = task
	if got := fixture.TaskObject()["status"]; got != outcome {
		t.Fatalf("ad hoc task status=%q want %q", got, outcome)
	}
	assertCompletionHistory(t, fixture.Env, task, outcome)
}

func assertEvidenceEngineRan(t *testing.T, witness, project string) {
	t.Helper()
	raw, err := os.ReadFile(witness)
	root := strings.TrimSpace(string(raw))
	if err != nil || !filepath.IsAbs(root) || root == project {
		t.Fatalf("fake engine did not run in a private fixture workspace: %q (%v)", root, err)
	}
}

func completionEvidenceRows(t *testing.T, env *e2eutil.LocalWorkerEnv, task string, declared, pool bool) []e2eutil.GateEvaluation {
	t.Helper()
	rows, err := e2eutil.ReadGateEvaluationsMCP(env.MCP, task)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"verification": "not_applicable", "code_review": "unavailable"}
	if declared {
		want["verification"] = "passed"
	}
	if pool {
		want["acceptance_check"] = "passed"
	}
	for _, row := range rows {
		if want[row.GateName] != row.Outcome {
			t.Fatalf("unexpected gate disposition: %+v", row)
		}
		delete(want, row.GateName)
		if row.GateName == "code_review" && (row.Passed || row.PolicyAction != "pass" || row.UnavailableReason != "provider_unavailable" || row.UnavailabilityClass != "unresolved") {
			t.Fatalf("fixture did not use the unresolved-provider waiver: %+v", row)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing audited gate dispositions: %v", want)
	}
	return rows
}

func assertEvidenceMarkers(t *testing.T, rows []e2eutil.GateEvaluation, declared, pool bool) {
	t.Helper()
	for _, row := range rows {
		if row.Outcome != "passed" {
			continue
		}
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		var marker struct {
			EvaluatedPass *bool `json:"evaluated_pass"`
		}
		want := row.GateName == "verification" && declared
		if err := json.Unmarshal(raw, &marker); err != nil || marker.EvaluatedPass == nil || *marker.EvaluatedPass != want {
			t.Errorf("evaluated pass for %s, pool=%t want %t: %s (%v)", row.GateName, pool, want, raw, err)
		}
		if row.GateName == "acceptance_check" {
			found := false
			for _, v := range row.Violations {
				found = found || (v.Type == "environment" && strings.Contains(v.Description, "unable to inspect workspace diff"))
			}
			if !found {
				t.Errorf("acceptance audit omitted the reason for the non-Git fixture's skip: %+v", row)
			}
		}
	}
}

func assertCompletionHistory(t *testing.T, env *e2eutil.LocalWorkerEnv, task, wanted string) {
	t.Helper()
	history := e2eutil.ToolObject(t, env.MCP.CallTool("tasks", map[string]any{"action": "list_status_history", "task_id": task, "limit": 200}))
	terminal := []string{}
	for _, entry := range history["history"].([]any) {
		if status, _ := entry.(map[string]any)["new_status"].(string); status == "completed" || status == "escalated" || status == "blocked" {
			terminal = append(terminal, status)
		}
	}
	if len(terminal) != 1 || terminal[0] != wanted {
		t.Fatalf("terminal history=%v want exactly one %s", terminal, wanted)
	}
}
