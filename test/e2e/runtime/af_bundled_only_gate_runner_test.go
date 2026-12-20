package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// Only work generation is stubbed. No review plugin is installed: the real
// bundled plugin, worker routing and durable audit must expose real gate outcomes.
func TestAFBundledOnlyStockWorkflow(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	seedAFVerificationWorkspace(t, env)
	projectID := env.CreateProject(t, "AF bundled stock workflow")
	// File tiers take precedence over process_name (ADR 0009). Keep both absent
	// so the project's stock default comes from the bundled pattern provider.
	for _, name := range []string{"process.yaml", "workflows/default.yaml"} {
		if _, err := os.Stat(filepath.Join(env.Root, ".weft", name)); !os.IsNotExist(err) {
			t.Fatalf("stock fixture must have no workflow file %s: %v", name, err)
		}
	}
	e2eutil.ToolObject(t, env.MCP.CallTool("projects", map[string]any{
		"action": "update", "project_id": projectID, "process_name": "software-engineering",
	}))
	taskID := env.CreateTask(t, projectID, "stock task", "LOCAL_WORKER_SUCCESS")
	// Use the project's default workflow, without an inline override.
	// The stock workflow's codex stages run in native sessions, which need a
	// resolved model (ADR 0022 section 4); enqueue refuses one without it.
	env.EnqueueTaskModel(t, taskID, "codex", "gpt-5")
	// Verify the actual lease carries the shipped bytes, not a local copy.
	var raw []byte
	if err := env.DB.QueryRow("SELECT task_spec FROM task_queue WHERE task_id=?", taskID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Workflow struct {
			ProcessName string `json:"process_name"`
			ProcessYAML string `json:"process_yaml"`
		} `json:"workflow"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	shipped, err := os.ReadFile(filepath.Join(e2eutil.FindRepoRoot(), "internal/plugin/bundled/staged/weft-local/workflows/software-engineering.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if payload.Workflow.ProcessName != "software-engineering" || payload.Workflow.ProcessYAML != string(shipped) {
		t.Fatal("stock lease does not contain the bundled software-engineering workflow")
	}
	stderr, stop := env.StartWorkerForRetention(t)
	// Complete used to discard the unstored tmpdir module. Delivery needs the generic artifact store handler follow-up.
	e2eutil.AssertTmpdirRunRetained(t, env.DB, env.Root, taskID, stderr, stop, "go.mod", "answer.go", "answer_test.go")
	e2eutil.AssertAFGateAudit(t, env, taskID, map[string]string{"verification": "passed", "acceptance_check": "passed", "code_review": "pass"})
	if t.Failed() {
		return
	}
	assertAFVerificationWorkspace(t, env)
}

func TestAFBundledOnlyAbsentOptOutEscalates(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	projectID := env.CreateProject(t, "AF bundled absent opt-out")
	taskID := env.CreateTask(t, projectID, "unavailable gate", "LOCAL_WORKER_SUCCESS")
	// Dispatch reads the active file through the shared loader. Deliberately
	// omit on_unavailable and install no review provider.
	workflow := `
process: {name: availability}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: in_progress}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checked]}
 - {from: checked, to: [in_progress]}
 - {from: in_progress, to: [checked]}
gate_bindings:
 - transition: {from: working, to: checked}
   gate: unserved_gate
gates:
  unserved_gate: {}
`
	if err := os.WriteFile(filepath.Join(env.Root, ".weft", "process.yaml"), []byte(workflow), 0600); err != nil {
		t.Fatal(err)
	}
	env.EnqueueTask(t, taskID, "codex")
	env.StartWorker(t)
	env.WaitForTask(t, taskID, func(task e2eutil.DBTask) bool { return task.Status == "escalated" }, e2eutil.WorkerTerminalTimeout)
	e2eutil.AssertAFGateAudit(t, env, taskID, map[string]string{"unserved_gate": "escalate"})
}

func TestAFBundledOnlyCustomVerification(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	seedAFVerificationWorkspace(t, env)
	projectID := env.CreateProject(t, "AF custom catalog gate")
	taskID := env.CreateTask(t, projectID, "catalog gate", "LOCAL_WORKER_SUCCESS")
	workflow := `
process: {name: catalog}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: in_progress}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checked]}
 - {from: checked, to: [in_progress]}
 - {from: in_progress, to: [checked]}
gate_bindings:
 - transition: {from: working, to: checked}
   gate: verification
gates:
  verification: {}
`
	if err := os.WriteFile(filepath.Join(env.Root, ".weft", "process.yaml"), []byte(workflow), 0600); err != nil {
		t.Fatal(err)
	}
	env.EnqueueTask(t, taskID, "codex")
	stderr, stop := env.StartWorkerForRetention(t)
	// Complete used to discard the unstored tmpdir module. Delivery needs the generic artifact store handler follow-up.
	e2eutil.AssertTmpdirRunRetained(t, env.DB, env.Root, taskID, stderr, stop, "go.mod", "answer.go", "answer_test.go")
	e2eutil.AssertAFGateAudit(t, env, taskID, map[string]string{"verification": "passed"})
	if t.Failed() {
		return
	}
	assertAFVerificationWorkspace(t, env)
}

// The executor creates real buildable output inside the provisioned sandbox.
// Writing files under env.root would miss the tmpdir worker's gate evidence root.
func seedAFVerificationWorkspace(t *testing.T, env *e2eutil.LocalWorkerEnv) {
	t.Helper()
	e2eutil.SeedAFVerificationWorkspaceAt(t, env.Root)
}

func assertAFVerificationWorkspace(t *testing.T, env *e2eutil.LocalWorkerEnv) {
	t.Helper()
	executorRoot, err := os.ReadFile(filepath.Join(env.Root, "executor-root"))
	if err != nil {
		t.Fatal(err)
	}
	gateRoot, err := os.ReadFile(filepath.Join(env.Root, "verification-root"))
	if err != nil {
		t.Fatal(err)
	}
	canonicalWorkspace := func(root string) string {
		t.Helper()
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			t.Fatalf("resolve workspace %q: %v", root, err)
		}
		return resolved
	}
	root := canonicalWorkspace(strings.TrimSpace(string(executorRoot)))
	verificationRoot := canonicalWorkspace(string(gateRoot))
	projectRoot, err := filepath.EvalSymlinks(env.Root)
	if err != nil {
		t.Fatal(err)
	}
	if verificationRoot != root || filepath.Base(root) != "checkout" || !strings.HasPrefix(filepath.Base(filepath.Dir(root)), "weft-ws-") || root == projectRoot {
		t.Fatalf("executor root=%q gate root=%q project root=%q", root, verificationRoot, projectRoot)
	}
	t.Logf("verification go test ran in executor sandbox %s (project root %s)", root, projectRoot)
}
