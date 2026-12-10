package e2eutil

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

// DocsWorkerCase selects the existing real-worker documentation fixture.
type DocsWorkerCase struct{ Current, WorkStage, ReplaceRoot bool }

// DocsReplacementRootScript replaces the attested directory identity while
// keeping its pathname. Shared with the landed worker-error audit regression.
const DocsReplacementRootScript = `lease_root=$(pwd -P)
mv "$lease_root" "$lease_root.host-allocation"
mkdir "$lease_root"
cd "$lease_root"
`

// DocsWorkerFixture owns one isolated project, reader and non-Git worker.
// Valid revision arms share a lease; replacement requires a fresh allocation.
type DocsWorkerFixture struct {
	env          *LocalWorkerEnv
	tmp          string
	stderr       string
	stop         func()
	original     []byte
	project      string
	revisionTask string
}

// NewDocsWorkerFixture starts before Git seeding to advertise ephemeral roots.
func NewDocsWorkerFixture(t *testing.T, binary string) *DocsWorkerFixture {
	t.Helper()
	started := time.Now()
	env := NewLocalWorkerEnvWithBinary(t, binary, 0, WorkerConfigYAML())
	tmp := t.TempDir()
	stderr, stop := AFStartWorkerWithBinary(t, binary, env.Root,
		BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv, "TMPDIR="+tmp,
			"E2E_ENGINE_EXEC_LOG="+env.ExecLog, "E2E_ENGINE_SLEEP_SECS=0", "WEFT_LOG_LEVEL=INFO"))
	t.Cleanup(func() {
		if t.Failed() {
			AFLogWorkerStderr(t, stderr)
		}
	})
	// Neither lease document can be confused with the source project's document.
	projectScript := strings.Replace(DocsCurrencySeedScript(false, filepath.Join(env.Root, "project-generator-root")), "\nstale\n", "\nproject-only\n", 1)
	cmd := exec.Command("sh", "-c", "set -eu\n"+projectScript)
	cmd.Dir = env.Root
	cmd.Env = BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(env.Home, "absent-gitconfig"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed project: %v %s", err, out)
	}
	original, err := os.ReadFile(filepath.Join(env.Root, "bin", "codex"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(original), "set -eu") {
		t.Fatal("fake executor seed insertion point missing")
	}
	f := &DocsWorkerFixture{env: env, tmp: tmp, stderr: stderr, stop: stop, original: original, project: env.CreateProject(t, "docs workspace")}
	t.Logf("docs fixture setup elapsed=%s", time.Since(started))
	return f
}

// AssertDocsCurrentWorkerWorkspace retains the independent runtime cases.
func AssertDocsCurrentWorkerWorkspace(t *testing.T, binary string, options DocsWorkerCase) {
	t.Helper()
	f := NewDocsWorkerFixture(t, binary)
	f.AssertWorkspace(t, options, false)
	f.stop()
}

// AssertWorkspace checks fresh public evidence, not another arm's assertion result.
// revision selects stale -> current engine turns on one attested lease. Each arm
// can independently initiate that run when selected with go test -run.
func (f *DocsWorkerFixture) AssertWorkspace(t *testing.T, options DocsWorkerCase, revision bool) {
	t.Helper()
	env, stop := f.env, f.stop
	observation := env.Root
	if revision {
		observation = filepath.Join(env.Root, map[bool]string{true: "current", false: "stale"}[options.Current])
	}
	if err := os.MkdirAll(observation, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(env.Root, "bin", "codex")
	original := f.original
	seed := fmt.Sprintf("pwd -P > %q\n", filepath.Join(observation, "executor-root")) +
		DocsCurrencySeedScript(options.Current, filepath.Join(observation, "workspace-generator-root"))
	if revision {
		for _, arm := range []string{"current", "stale"} {
			if err := os.MkdirAll(filepath.Join(env.Root, arm), 0700); err != nil {
				t.Fatal(err)
			}
		}
		turn := func(current bool, arm string) string {
			return fmt.Sprintf("pwd -P > %q\n", filepath.Join(env.Root, arm, "executor-root")) + DocsCurrencySeedScript(current, filepath.Join(env.Root, arm, "workspace-generator-root"))
		}
		seed = "if test -f .weft/docs-seeded; then\n" + turn(true, "current") + "else\n" + turn(false, "stale") + "fi\ntouch .weft/docs-seeded\n"
	}
	if options.ReplaceRoot {
		seed = DocsReplacementRootScript + seed
	}
	from := "inspect"
	states := " - {name: bridge}\n - {name: inspect}\n"
	transitions := " - {from: working, to: [bridge]}\n - {from: bridge, to: [inspect]}\n - {from: inspect, to: [done]}\n"
	// Keep the original automatic edge beyond lookahead; a dedicated revising
	// work state is a direct predecessor so rejection can rewind on the SAME lease.
	if revision {
		states += " - {name: revising, executor_action: execute}\n"
		transitions = " - {from: working, to: [bridge]}\n - {from: bridge, to: [inspect]}\n - {from: revising, to: [inspect]}\n - {from: inspect, to: [done, revising]}\n"
	}
	if options.WorkStage {
		from, states = "working", ""
		transitions = " - {from: working, to: [done]}\n"
	}
	// Complete validates the persisted work status independently of route names.
	transitions += " - {from: done, to: [in_progress]}\n - {from: in_progress, to: [done]}\n"
	// Two non-work states keep the auto binding beyond findGateAhead's
	// one-hop lookahead, so the inspect->done row comes from the auto path.
	workflow := fmt.Sprintf(`process: {name: docs-worker}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: in_progress}
%s - {name: done, terminal: true, terminal_kind: success}
transitions:
%sgates: {docs_current: {}}
gate_bindings:
 - {transition: {from: %s, to: done}, gate: docs_current, auto: true}
`, states, transitions, from)
	if err := os.WriteFile(filepath.Join(env.Root, ".weft", "process.yaml"), []byte(workflow), 0600); err != nil {
		t.Fatal(err)
	}
	task := f.revisionTask
	if !revision || task == "" {
		if err := execproc.WriteExecutable(path, []byte(strings.Replace(string(original), "set -eu", "set -eu\n"+seed, 1)), 0755); err != nil { // #nosec G703 -- fake executor beneath the fixture's private root.
			t.Fatal(err)
		}
		task = env.CreateTask(t, f.project, "docs currency", "LOCAL_WORKER_SUCCESS")
		env.EnqueueTask(t, task, "codex")
		if revision {
			f.revisionTask = task
		}
	}
	wantOutcome := "rejected"
	wantPass := options.Current && !options.ReplaceRoot
	if wantPass {
		wantOutcome = "passed"
	}
	if options.ReplaceRoot {
		wantOutcome = "error"
	}
	var row GateEvaluation
	deadline := time.Now().Add(WorkerTerminalTimeout)
	for {
		rows, err := ReadGateEvaluationsMCP(env.MCP, task)
		if err != nil {
			t.Fatal(err)
		}
		for _, candidate := range rows {
			if revision && candidate.Outcome != wantOutcome && candidate.Outcome != "error" {
				continue
			}
			if candidate.GateName == "docs_current" {
				row = candidate
				break
			}
		}
		if row.GateName != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing docs_current row via tasks list_gate_evaluations: %+v", rows)
		}
		time.Sleep(25 * time.Millisecond)
	}
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("D2_DOCS_ROW %s", encoded)
	if row.SchemaVersion != 1 || row.EvaluationID == "" || row.ProgressID == "" || row.TaskID != task || row.FromState != from || row.ToState != "done" || row.Attempt != 1 || row.Outcome != wantOutcome || row.Passed != wantPass || row.UnavailableReason != "" || row.PolicyAction != "none" || row.Engine != "codex" || row.Model != "" {
		t.Fatalf("unexpected docs_current audit: got=%+v want outcome=%s passed=%t", row, wantOutcome, wantPass)
	}
	if options.ReplaceRoot {
		if row.ErrorClass != "malformed_evidence" || !strings.Contains(row.Diagnostic, "lease_root_mismatch") || len(row.Violations) != 0 {
			t.Fatalf("replacement root refusal: %+v", row)
		}
		WorkerConcurrencyWait(t, "forged-root task did not fail once", func() bool {
			current := ToolObject(t, env.MCP.CallTool("tasks", map[string]any{"action": "get", "task_id": task}))
			return current["status"] == "blocked"
		})
		stop()
		rows, err := ReadGateEvaluationsMCP(env.MCP, task)
		if err != nil || len(rows) != 1 || rows[0].EvaluationID != row.EvaluationID {
			t.Fatalf("forged-root audit count/identity: %+v %v", rows, err)
		}
		escalations := ToolObject(t, env.MCP.CallTool("tasks", map[string]any{"action": "list_escalations", "task_id": task}))
		data, ok := escalations["data"].([]any)
		if !ok || len(data) != 0 {
			t.Fatalf("ineligible root error escalated: %v", escalations)
		}
		history := ToolObject(t, env.MCP.CallTool("tasks", map[string]any{"action": "list_status_history", "task_id": task, "limit": 200}))
		entries, ok := history["history"].([]any)
		if !ok {
			t.Fatalf("missing public history: %v", history)
		}
		receipt, err := time.Parse(time.RFC3339Nano, row.LoggedAt)
		if err != nil {
			t.Fatal(err)
		}
		failures := 0
		for _, entry := range entries {
			h, ok := entry.(map[string]any)
			if !ok {
				t.Fatalf("invalid history: %v", entry)
			}
			if h["new_status"] == "blocked" {
				failures++
				changed, err := time.Parse(time.RFC3339Nano, StringField(t, h, "changed_at"))
				if err != nil {
					t.Fatal(err)
				}
				if receipt.After(changed) {
					t.Errorf("audit followed terminal failure: receipt=%s failure=%s", receipt, changed)
				}
			}
			if h["new_status"] == "done" || h["new_status"] == "completed" || h["new_status"] == "escalated" {
				t.Errorf("forged root reached %v", h)
			}
		}
		if failures != 1 {
			t.Errorf("failure history count=%d: %v", failures, history)
		}
		for _, name := range []string{"workspace-generator-root", "project-generator-root"} {
			if _, err := os.Stat(filepath.Join(env.Root, name)); !os.IsNotExist(err) {
				t.Errorf("refused root executed generator %s: %v", name, err)
			}
		}
		executorRoot, err := os.ReadFile(filepath.Join(observation, "executor-root"))
		if err != nil {
			t.Fatal(err)
		}
		assertDocsTmpRoot(t, env.DB, task, strings.TrimSpace(string(executorRoot)))
		return
	}
	if options.Current || revision {
		// Complete used to discard the unstored tmpdir docs. Delivery needs the generic artifact store handler follow-up.
		deliverables := []string{"currency.md", "generate.sh", ".weft/doc-generators.yaml"}
		if revision {
			deliverables = append(deliverables, ".weft/docs-seeded")
		}
		AssertTmpdirRunRetained(t, env.DB, env.Root, task, f.stderr, stop, deliverables...)
	}
	if revision {
		rows, err := ReadGateEvaluationsMCP(env.MCP, task)
		if err != nil || len(rows) != 2 {
			t.Fatalf("revision audits: want exactly rejected then passed: %+v %v", rows, err)
		}
		outcomes := map[string]GateEvaluation{}
		for _, r := range rows {
			outcomes[r.Outcome] = r
		}
		rejected, passed := outcomes["rejected"], outcomes["passed"]
		if rejected.EvaluationID == "" || passed.EvaluationID == "" || rejected.EvaluationID == passed.EvaluationID || rejected.LoggedAt >= passed.LoggedAt {
			t.Fatalf("revision audit identity/order: %+v", rows)
		}
	}

	// Independent stale cases stop at rejection; shared cases finish their revision.
	if !revision && !options.Current {
		stop()
	}
	if !options.Current && (len(row.Violations) != 2 || row.Violations[0].Type != "stale_region" || row.Violations[1].Type != "standalone_check_verdict" || row.Violations[1].Severity != "INFO") {
		t.Fatalf("want stale lease finding: %+v", row)
	}
	executorRoot, err := os.ReadFile(filepath.Join(observation, "executor-root"))
	if err != nil {
		t.Fatal(err)
	}
	gateRoot, err := os.ReadFile(filepath.Join(observation, "workspace-generator-root"))
	if err != nil {
		t.Fatal(err)
	}
	root := strings.TrimSpace(string(executorRoot))
	assertDocsTmpRoot(t, env.DB, task, root)
	if revision {
		other := "current"
		if options.Current {
			other = "stale"
		}
		otherRoot, err := os.ReadFile(filepath.Join(env.Root, other, "executor-root"))
		if err != nil || strings.TrimSpace(string(otherRoot)) != root {
			t.Fatalf("revision changed lease root: root=%s other=%s err=%v", root, otherRoot, err)
		}
	}
	if strings.TrimSpace(string(gateRoot)) != root {
		t.Fatalf("executor=%q generator=%q", executorRoot, gateRoot)
	}
	if _, err := os.Stat(filepath.Join(env.Root, "project-generator-root")); !os.IsNotExist(err) {
		t.Fatalf("worker evaluated project fixture instead of lease: %v", err)
	}
	t.Logf("docs_current receipt=%s outcome=%s attempt=%d lease=%s", row.ProgressID, row.Outcome, row.Attempt, root)
}

// assertDocsTmpRoot checks the run executed in its ephemeral tmpdir
// allocation: the checkout of the private allocation acquisition recorded for
// the task's queue row, under the worker runtime root rather than TMPDIR.
func assertDocsTmpRoot(t *testing.T, db *sql.DB, task, root string) {
	t.Helper()
	var recorded sql.NullString
	if err := db.QueryRow(`SELECT external_effect_recovery_runtime_locator FROM task_queue WHERE task_id=?`, task).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	allocation := filepath.Dir(root)
	// A refused run's allocation is already cleaned up; its root persists.
	parent, err := filepath.EvalSymlinks(filepath.Dir(recorded.String))
	canonical := filepath.Join(parent, filepath.Base(recorded.String))
	if err != nil || !recorded.Valid {
		t.Fatalf("task %s has no recorded tmpdir allocation: %+v %v", task, recorded, err)
	}
	if filepath.Base(root) != "checkout" || allocation != canonical || !strings.HasPrefix(filepath.Base(allocation), "weft-ws-") {
		t.Fatalf("executor root=%q want the checkout of recorded allocation %q", root, canonical)
	}
}

func DocsCurrencySeedScript(current bool, observation string) string {
	body := "stale"
	if current {
		body = "current"
	}
	return fmt.Sprintf(`
git init -q
mkdir -p .weft
cat > currency.md <<'DOC'
<!-- weft:generated id=currency -->
%s
<!-- /weft:generated id=currency -->
DOC
git add -- currency.md
cat > generate.sh <<'SCRIPT'
pwd -P > %q
printf 'current\n'
SCRIPT
cat > .weft/doc-generators.yaml <<'REGISTRY'
version: 1
generators:
  currency:
    command: [sh, ./generate.sh]
    description: workspace fixture
    target: currency.md
    timeout: 5s
REGISTRY
`, body, observation)
}
