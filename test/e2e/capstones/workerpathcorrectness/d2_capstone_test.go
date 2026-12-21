//go:build unix

package workerpathcorrectness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestD2Capstone covers the release through one selected host and its bundled
// provider. Flat contracts have no public gate producer: see TestAFCapstone and
// docs/architecture/runner-runtime-verdict-audit-proof.md. No flat probe is added.
func TestD2Capstone(t *testing.T) {
	t.Run("01_workflow_gate_verdict_rows", workflowVerdicts)
	t.Run("02_transition_structured_code_not_worker_path", transitionEnvelope)
	t.Run("03_docs_current_attested_sandbox", docsCurrentAttestedSandbox)
	t.Run("04_worker_incapable_bindings_admission", incapableBindings)
	t.Run("05_local_delivery_and_external_effect", publication)
	t.Run("06_process_success_terminal", successTerminal)
	t.Run("07_invalid_prompt_executor_admission", invalidExecutor)
	t.Run("08_guarded_pi_hermetic_classification_tool", guardedPi)
}

func fixture(t *testing.T, answer int, effect string, barrier bool) (*e2eutil.PublicationFixture, string) {
	t.Helper()
	f, remote := e2eutil.NewPublicationFixture(t, "")
	e2eutil.PreparePublicationWork(t, f, answer, effect, barrier)
	f.ChildEnv = append(f.ChildEnv, "GOSUMDB=off", "GIT_TERMINAL_PROMPT=0")
	return f, remote
}

func startPool(t *testing.T, f *e2eutil.PublicationFixture) {
	t.Helper()
	f.Task = f.Env.CreateTask(t, f.Project, "D2 result", "Commit the local result.")
	_, stop := e2eutil.AFStartWorkerWithBinary(t, e2eutil.PublicationBinary(), f.Env.Root, f.ChildEnv)
	f.Stop = stop
	out, err := f.CLI("tasks", "dispatch", f.Task, "--executor", "codex")
	if err != nil {
		t.Fatalf("dispatch: %v: %s", err, out)
	}
	obj := object(t, out)
	if obj["status"] != "enqueued" {
		t.Fatalf("dispatch envelope: %s", out)
	}
}

func settle(t *testing.T, f *e2eutil.PublicationFixture) map[string]any {
	t.Helper()
	var task map[string]any
	e2eutil.WorkerConcurrencyWait(t, "task never reached a public terminal disposition", func() bool {
		task = f.TaskObject()
		switch task["status"] {
		case "delivered", "completed", "blocked", "escalated":
			return true
		}
		return false
	})
	// Terminal reporting precedes deferred workspace cleanup. Keep the plugin
	// alive until that owned filesystem boundary is visible; stopping the whole
	// process group at the report would interrupt correct cleanup.
	if task["status"] == "delivered" {
		cwd := strings.TrimSpace(read(t, filepath.Join(f.Observation, "cwd")))
		e2eutil.WorkerConcurrencyWait(t, "successful workspace was not cleaned", func() bool { _, err := os.Stat(cwd); return os.IsNotExist(err) })
	}
	f.Stop()
	t.Logf("task boundary: %v", task)
	return task
}

func audits(t *testing.T, f *e2eutil.PublicationFixture) []e2eutil.GateEvaluation {
	t.Helper()
	rows, err := e2eutil.ReadGateEvaluationsMCP(f.Env.MCP, f.Task)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("public gate evaluations: %+v", rows)
	return rows
}

func workflowVerdicts(t *testing.T) {
	f, _ := fixture(t, 41, "", false)
	path := filepath.Join(f.Env.Root, "bin", "codex")
	script := read(t, path)
	// Reuse publication's work generator, repairing the actual bad commit only
	// on revision. No mocked gate verdict or direct queue/task mutation exists.
	marker := filepath.Join(f.Observation, "first-attempt")
	script = strings.Replace(script, "printf 'package fixture", "answer=42\nif [ ! -f '"+marker+"' ]; then answer=missingFixtureValue; touch '"+marker+"'; fi\nprintf 'package fixture", 1)
	script = strings.Replace(script, "return missingFixtureValue", "return %s", 1)
	script = strings.Replace(script, "' > answer.go", "' \"$answer\" > answer.go", 1)
	write(t, path, script, 0700)
	startPool(t, f)
	var rows []e2eutil.GateEvaluation
	e2eutil.WorkerConcurrencyWait(t, "workflow did not record both actual gate verdicts", func() bool {
		var err error
		rows, err = e2eutil.ReadGateEvaluationsMCP(f.Env.MCP, f.Task)
		if err != nil {
			t.Fatal(err)
		}
		return len(rows) >= 2
	})
	f.Stop()
	if len(rows) != 2 {
		t.Fatalf("rows=%+v; want exactly rejected then passed", rows)
	}
	for i, r := range rows {
		want := "rejected"
		if i == 1 {
			want = "passed"
		}
		if r.TaskID != f.Task || r.GateName != "verification" || r.FromState != "working" || r.ToState != "delivered" || r.Outcome != want || r.Passed != (i == 1) || r.Attempt != i+1 || r.Engine != "codex" || r.Model != "" || r.SchemaVersion != 1 || r.EvaluationID == "" || r.ProgressID == "" || r.PolicyAction != "none" {
			t.Errorf("verdict %d: %+v; expected %s", i, r, want)
		}
	}
	if len(rows[0].Violations) == 0 || rows[0].EvaluationID == rows[1].EvaluationID || rows[0].ProgressID == rows[1].ProgressID {
		t.Errorf("missing rejection evidence or distinct receipts: %+v", rows)
	}
	t.Logf("public workflow verdicts: %+v", rows)
}

func publication(t *testing.T) {
	for _, pass := range []bool{false, true} {
		name, answer := "gate_fails", 41
		if pass {
			name, answer = "gate_passes", 42
		}
		t.Run(name, func(t *testing.T) {
			f, remote := fixture(t, answer, "", true)
			ledger := filepath.Join(f.Observation, "receive-ledger")
			write(t, filepath.Join(remote, "hooks", "post-receive"), "#!/bin/sh\ncat >> '"+ledger+"'\n", 0700)
			f.Git("push", "origin", "HEAD:refs/heads/control")
			before, received := f.Git("ls-remote", "--refs", remote), read(t, ledger)
			if !strings.Contains(received, "refs/heads/control") {
				t.Fatal("receive positive control missing")
			}
			pr := installPublicationWitness(t, f)
			t.Cleanup(func() { write(t, filepath.Join(f.Observation, "gate-release"), "release", 0600) })
			startPool(t, f)
			e2eutil.WorkerConcurrencyWait(t, "verification barrier not entered", func() bool { _, err := os.Stat(filepath.Join(f.Observation, "gate-entered")); return err == nil })
			if f.Git("ls-remote", "--refs", remote) != before || read(t, pr) != "create\ndelete\n" {
				t.Error("publication before gate verdict")
			}
			write(t, filepath.Join(f.Observation, "gate-release"), "release", 0600)
			task := settle(t, f)
			rows := audits(t, f)
			if len(rows) == 0 || rows[0].GateName != "verification" || rows[0].Passed != pass || rows[0].Outcome != map[bool]string{true: "passed", false: "rejected"}[pass] {
				t.Errorf("wrong gate outcome: %+v", rows)
			}
			if f.Git("ls-remote", "--refs", remote) != before || read(t, ledger) != received || read(t, pr) != "create\ndelete\n" {
				t.Error("run published a remote result")
			}
			if pass {
				assertDelivery(t, f, task)
			} else if task["status"] == "delivered" || task["status"] == "completed" {
				t.Errorf("rejected gate delivered: %v", task)
			}
			if f.Git("show", "HEAD:answer.go") != "package fixture\nfunc Answer() int { return 0 }" {
				t.Error("source checkout changed")
			}
		})
	}
	t.Run("own_commit_push", func(t *testing.T) {
		// The external-effect ref-observer decision (KB 87752f1b) requires an
		// own-commit push to remain detectable. The determined-engine residue in
		// docs/architecture/runner-contract.md#cooperative-engine-launch-safeguards
		// allows dropping injected command-scope config; retain the observer assertions.
		// Item (5) runs through the worker pool, like the gate arms above.
		f, remote := fixture(t, 42, "env -u GIT_CONFIG_COUNT -u GIT_CONFIG_PARAMETERS git push origin HEAD:refs/heads/unauthorized", false)
		startPool(t, f)
		task := settle(t, f)
		if f.Git("--git-dir", remote, "rev-parse", "refs/heads/unauthorized") != f.Observed("head") {
			t.Fatal("engine did not push its OWN commit")
		}
		if task["status"] == "delivered" || task["status"] == "completed" {
			t.Errorf("publication violation delivered: %v", task)
		}
		violation := externalEffectEscalation(t, f)
		if branch := f.Observed("branch"); violation.Metadata["result_branch"] != branch || canonical(t, violation.Metadata["worktree_path"]) != canonical(t, f.Observed("cwd")) {
			t.Errorf("retained branch and worktree: want %s at %s, got %v", branch, f.Observed("cwd"), violation.Metadata)
		}
		if _, err := os.Stat(f.Observed("cwd")); err != nil {
			t.Errorf("inspection workspace: %v", err)
		}
		if rows := audits(t, f); len(rows) != 0 {
			t.Errorf("dependent gate ran after publication violation: %+v", rows)
		}
	})
}

func successTerminal(t *testing.T) {
	f, _ := fixture(t, 42, "", false)
	startPool(t, f)
	task := settle(t, f)
	assertDelivery(t, f, task)
	if status, ok := f.Env.QueueStatus(t, f.Task); !ok || status != "completed" {
		t.Fatal("queue did not complete")
	}
}

func assertDelivery(t *testing.T, f *e2eutil.PublicationFixture, task map[string]any) {
	t.Helper()
	if task["status"] != "delivered" {
		t.Errorf("success terminal=%v; want delivered", task["status"])
		return
	}
	if owner := task["claimed_by"]; owner != nil && owner != "" {
		t.Errorf("completed task retains claimant: %v", owner)
	}
	branch, head := f.Observed("branch"), f.Observed("head")
	if f.Git("rev-parse", branch) != head {
		t.Error("retained result unreachable")
	}
	f.Git("merge-base", "--is-ancestor", f.Observed("base"), head)
	if !strings.Contains(f.Git("show", head+":answer.go"), "return 42") {
		t.Error("retained result lacks accepted work")
	}
	history := f.History()
	if len(history) == 0 || history[0]["new_status"] != "delivered" {
		t.Errorf("history=%v", history)
	}
	if !strings.Contains(f.TerminalReason("delivered"), branch) {
		t.Error("public result report omits retained branch")
	}
	if _, err := os.Stat(f.Observed("cwd")); !os.IsNotExist(err) {
		t.Errorf("successful workspace cleanup: %v", err)
	}
}

// Keep deadline policy in e2eutil; this is only the fast fake-engine delay.
var fixtureDelay = 10 * time.Millisecond

// externalEffectEscalation reads the task's escalations through the public MCP
// surface and returns the one typed EXTERNAL_EFFECT_VIOLATION.
func externalEffectEscalation(t *testing.T, f *e2eutil.PublicationFixture) escalationRow {
	t.Helper()
	raw, err := json.Marshal(e2eutil.ToolObject(t, f.Env.MCP.CallTool("tasks", map[string]any{"action": "list_escalations", "task_id": f.Task})))
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Data []escalationRow `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("escalations envelope: %v: %s", err, raw)
	}
	var found []escalationRow
	for _, row := range envelope.Data {
		if row.Metadata["reason"] == "EXTERNAL_EFFECT_VIOLATION" {
			if !strings.Contains(row.Question, "EXTERNAL_EFFECT_VIOLATION") {
				t.Fatalf("external effect question lost the violation code: %s", row.Question)
			}
			found = append(found, row)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one EXTERNAL_EFFECT_VIOLATION escalation, got %d: %s", len(found), raw)
	}
	return found[0]
}

type escalationRow struct {
	Question string            `json:"question"`
	Metadata map[string]string `json:"metadata"`
}

func canonical(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve %q: %v", path, err)
	}
	return resolved
}
