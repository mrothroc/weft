package runtime

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// Only work generation is fake. The worker, docs gate, audit recording and
// completion history use the selected binary and its real bundled plugin.
func TestWorkflowCompletionSummaryWorker(t *testing.T) {
	binary := e2eutil.ResolveCapstoneBinary(t).Binary
	env := e2eutil.NewLocalWorkerEnvWithBinary(t, binary, 10*time.Millisecond, e2eutil.WorkerConfigYAML())
	// Seed a git project before worker registration to select persistent_project.
	seed := exec.Command("sh", "-c", "set -eu\n"+e2eutil.DocsCurrencySeedScript(false, filepath.Join(env.Root, "generator-root")))
	seed.Dir = env.Root
	if output, err := seed.CombinedOutput(); err != nil {
		t.Fatalf("seed project: %v: %s", err, output)
	}
	// Managed leases start at source HEAD; include exactly the gate's fixture inputs.
	for _, args := range [][]string{
		{"add", "--", "currency.md", "generate.sh", ".weft/doc-generators.yaml"},
		{"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-m", "gate fixture"},
	} {
		cmd := exec.Command("git", append([]string{"-C", env.Root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("commit fixture: %v\n%s", err, out)
		}
	}
	const workflow = `process: {name: completion-summary}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: in_progress}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [done]}
 - {from: done, to: [in_progress]}
 - {from: in_progress, to: [done]}
gates: {docs_current: {}}
gate_bindings:
 - transition: {from: working, to: done}
   gate: docs_current
   auto: true
`
	if err := os.WriteFile(filepath.Join(env.Root, ".weft", "process.yaml"), []byte(workflow), 0600); err != nil { // #nosec G703 -- path beneath the test-owned temporary project.
		t.Fatal(err)
	}
	executorPath := filepath.Join(env.Root, "bin", "codex")
	original, err := os.ReadFile(executorPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(original), "set -eu") {
		t.Fatal("fake executor insertion point missing")
	}
	// First execution leaves stale docs; the one revision repairs them. This
	// counter is fixture work-generation state, not the audit used by assertions.
	work := fmt.Sprintf(`
 pwd -P > %q
 if [ -f %q ]; then
   sed 's/^stale$/current/' currency.md > currency.next
   mv currency.next currency.md
   git add -- currency.md
   git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm 'fixture docs repair'
   git rev-parse HEAD > %q
 else
   git rev-parse --path-format=absolute --git-common-dir > %q
   git symbolic-ref HEAD > %q
   git rev-parse HEAD > %q
   touch %q
 fi
`, filepath.Join(env.Root, "executor-root"), filepath.Join(env.Root, "first-execution"), filepath.Join(env.Root, "result-head"), filepath.Join(env.Root, "result-common"), filepath.Join(env.Root, "result-branch"), filepath.Join(env.Root, "result-base"), filepath.Join(env.Root, "first-execution"))
	if err := os.WriteFile(executorPath, []byte(strings.Replace(string(original), "set -eu", "set -eu\n"+work, 1)), 0755); err != nil { // #nosec G703 -- fake executor beneath the test-owned temporary project.
		t.Fatal(err)
	}
	project := env.CreateProject(t, "completion summary")
	task := env.CreateTask(t, project, "repair generated docs", "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, task, "codex")
	stderr, stop := e2eutil.AFStartWorkerWithBinary(t, binary, env.Root, e2eutil.BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv, "E2E_ENGINE_EXEC_LOG="+env.ExecLog, "E2E_ENGINE_SLEEP_SECS="+env.SleepValue))
	t.Cleanup(func() {
		if t.Failed() {
			e2eutil.AFLogWorkerStderr(t, stderr)
		}
	})
	deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
	for {
		current := e2eutil.ToolObject(t, env.MCP.CallTool("tasks", map[string]any{"action": "get", "task_id": task}))
		status := e2eutil.StringField(t, current, "status")
		if status == "done" {
			break
		}
		if status == "blocked" || status == "escalated" || time.Now().After(deadline) {
			t.Fatalf("workflow did not complete: %v", current)
		}
		time.Sleep(25 * time.Millisecond)
	}
	stop()
	rows, err := e2eutil.ReadGateEvaluationsMCP(env.MCP, task)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("audit rows=%+v, want rejected then passed", rows)
	}
	for i, row := range rows {
		want := []string{"rejected", "passed"}[i]
		if row.GateName != "docs_current" || row.Outcome != want || row.Passed != (i == 1) || row.Attempt != i+1 || row.TaskID != task || row.Engine != "codex" || row.FromState != "working" || row.ToState != "done" || row.ProgressID == "" || row.EvaluationID == "" {
			t.Fatalf("unexpected audit row: %+v", row)
		}
	}
	history := e2eutil.ToolObject(t, env.MCP.CallTool("tasks", map[string]any{"action": "list_status_history", "task_id": task, "limit": 200}))
	pagination, ok := history["pagination"].(map[string]any)
	if !ok || pagination["has_more"] != false {
		t.Fatalf("history truncated: %v", history)
	}
	entries, ok := history["history"].([]any)
	if !ok {
		t.Fatalf("history absent: %v", history)
	}
	readResult := func(name string) string {
		value, err := os.ReadFile(filepath.Join(env.Root, name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(value))
	}
	resultSummary := fmt.Sprintf("; workspace_result_ref repository_common_dir=%q branch=%s base_commit=%s head_commit=%s", readResult("result-common"), readResult("result-branch"), readResult("result-base"), readResult("result-head"))
	completions := 0
	for _, entry := range entries {
		h := entry.(map[string]any)
		if h["new_status"] != "done" {
			continue
		}
		completions++
		want := fmt.Sprintf("completed: %d gate evaluations, 1 revisions (this run)", len(rows)) + resultSummary
		// Keep the exact counts and named managed result in the durable completion reason.
		if h["change_reason"] != want {
			t.Fatalf("completion reason=%q, want %q; rows=%+v", h["change_reason"], want, rows)
		}
	}
	if completions != 1 {
		t.Fatalf("completion transitions=%d; history=%v", completions, history)
	}
	root, err := filepath.EvalSymlinks(env.Root)
	if err != nil {
		t.Fatal(err)
	}
	leaseRoot := ""
	for _, name := range []string{"executor-root", "generator-root"} {
		value, err := os.ReadFile(filepath.Join(env.Root, name))
		if err != nil {
			t.Fatal(err)
		}
		observed := strings.TrimSpace(string(value))
		if observed == root || observed == "" {
			t.Fatalf("%s used source or empty root %q", name, observed)
		}
		if leaseRoot == "" {
			leaseRoot = observed
		}
		if observed != leaseRoot {
			t.Fatalf("%s used %q, want lease root %q", name, observed, leaseRoot)
		}
		home, err := filepath.EvalSymlinks(env.Home)
		if err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(e2eutil.WorkerRuntime(t, home, e2eutil.BuildTestEnv(home, "")).Workspaces(), observed)
		if err != nil || !filepath.IsLocal(rel) {
			t.Fatalf("%s root is outside managed base: %q", name, observed)
		}
	}
}
