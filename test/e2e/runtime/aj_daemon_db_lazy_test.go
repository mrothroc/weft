package runtime

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestAJDaemonDBCreatedAfterMCPStartStillRedispatches pins the lazy-open defect
// in internal/app/app_executors.go: the MCP daemon tool attaches its escalation
// provider ONLY when <projectRoot>/.weft/daemon.db already exists at MCP START
// (an os.Stat gate). A session that begins before any escalation therefore
// refuses `daemon action=redispatch` with
// "redispatch unavailable: escalation provider not configured", even after a
// worker creates daemon.db by escalating in that SAME session.
//
// The two existing AF tests work around this by starting a SECOND MCP session
// after daemon.db exists (af_resume_workspace_test.go's `resumeMCP`; the fresh
// `startMCPWithBinary` in af_capstone_test.go). This test drives redispatch on
// the ORIGINAL session — the one created during env setup, before daemon.db
// existed — and asserts it succeeds. It is the regression boundary for the fix:
// the escalation store must be opened lazily on first use, not gated at boot.
//
// Shape mirrors af_resume_workspace_test.go's escalation setup (same deadjudge
// review plugin, same revision-budget tuning) except for which session calls
// redispatch.
func TestAJDaemonDBCreatedAfterMCPStartStillRedispatches(t *testing.T) {
	// newLocalWorkerEnv starts the original MCP session as part of env setup.
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)

	// PREMISE: daemon.db must NOT exist at the moment that original session was
	// started. This is what makes the test non-vacuous — if the store were
	// already present the boot-time os.Stat gate would pass and redispatch would
	// succeed for an unrelated reason. Fail loudly rather than pass silently.
	daemonDBPath := filepath.Join(env.Root, ".weft", "daemon.db")
	_, statErr := os.Stat(daemonDBPath)
	if statErr == nil {
		t.Fatalf("premise violated: %s already exists when the original MCP session was started; the lazy-open defect cannot be exercised", daemonDBPath)
	}
	if !os.IsNotExist(statErr) {
		t.Fatalf("stat %s: %v", daemonDBPath, statErr)
	}
	t.Logf("PREMISE: %s does not exist at original MCP session start (stat err=%v)", daemonDBPath, statErr)

	// The deadjudge review owner always rejects, so the run escalates on budget
	// exhaustion — creating .weft/daemon.db as a side effect. Identical to
	// af_resume_workspace_test.go's escalation setup.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e2eutil.WriteReviewGateVerdict(w, r, false)
	}))
	defer srv.Close()
	dir := filepath.Join(env.Root, ".weft", "plugins", "deadjudge")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"name":"deadjudge","version":"0.1.0","transport":"http","endpoint":%q,"components":{"review":{"enabled":true,"handles_gate_types":["verification","acceptance_check","code_review","design_review","llm_review"],
		"config":{"review_kind_by_type":{"verification":[],"acceptance_check":[],"code_review":["change"],"design_review":["change"],"llm_review":["change"]}}}}}`, srv.URL)
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}

	project := e2eutil.StringField(t, e2eutil.ToolObject(t, env.MCP.CallTool("projects", map[string]any{
		"action": "create", "name": "daemon db lazy", "process_name": "software-engineering",
	})), "id")
	task := env.CreateTask(t, project, "daemon db lazy redispatch", "LOCAL_WORKER_SUCCESS")
	// The stock workflow's codex stages run in native sessions, which need a
	// resolved model (ADR 0022 section 4); enqueue refuses one without it.
	enqueue := env.MCP.CallTool("daemon", map[string]any{"action": "enqueue", "task_id": task, "executor": "codex", "workflow": "software-engineering", "model": "gpt-5"})
	if got := e2eutil.ToolObject(t, enqueue)["status"]; got != "enqueued" {
		t.Fatalf("enqueue status=%v", got)
	}

	// Budget tuning only — the ONE task_queue UPDATE the af_ tests establish is
	// acceptable (it shortens the run, it does not inject workflow/task state).
	// No other SQL writes.
	var raw []byte
	if err := env.DB.QueryRow("SELECT task_spec FROM task_queue WHERE task_id=?", task).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	contract, ok := payload["contract"].(map[string]any)
	if !ok {
		t.Fatalf("missing queue contract: %s", raw)
	}
	contract["revision_budget"] = 2
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.DB.Exec("UPDATE task_queue SET task_spec=? WHERE task_id=?", raw, task); err != nil {
		t.Fatal(err)
	}

	_, stopWorker := afStartWorker(t, env)
	env.WaitForTask(t, task, func(task e2eutil.DBTask) bool { return task.Status == "escalated" }, e2eutil.WorkerTerminalTimeout)

	// Read through the ORIGINAL MCP peer on both sides of the stop. This
	// distinguishes a lost/restarted reader from successful clean deregistration.
	assertLiveness := func(want string, admitted bool) {
		t.Helper()
		report := e2eutil.ToolObject(t, env.MCP.CallTool("worker", map[string]any{"action": "liveness"}))
		if report["state"] != want || report["dispatch_admitted"] != admitted {
			t.Fatalf("original MCP liveness: got %v, want state=%s admitted=%v", report, want, admitted)
		}
		t.Logf("original MCP liveness state=%v dispatch_admitted=%v", report["state"], report["dispatch_admitted"])
	}
	assertLiveness("live", true)
	// The worker's escalation created daemon.db in the same session that is
	// still open. Join its drain before inspecting the escalation's workspace.
	stopWorker()
	assertLiveness("absent", false)
	first := e2eutil.AFWaitEscalations(t, daemonDBPath, task, 1)[0]
	e2eutil.AFLogBudgetEscalation(t, first, 3)

	// A cleanly stopped worker is not a consumer. Before isolation this test
	// accidentally depended on its stale pulse surviving group SIGTERM.
	refused := env.MCP.CallTool("daemon", map[string]any{"action": "redispatch", "task_id": task, "model": "gpt-5", "executor": "codex"})
	if !e2eutil.ParseToolResult(t, refused).IsError || !strings.Contains(string(refused), "no worker daemon is draining") {
		t.Fatalf("stopped-worker redispatch was not refused: %s", refused)
	}
	if got := env.GetTask(t, task); got.Status != "escalated" {
		t.Fatalf("refused redispatch changed task status: %s", got.Status)
	}

	// Preserve the live-consumer precondition while testing lazy escalation
	// reads through the ORIGINAL session. The other resume fixtures likewise
	// start their replacement worker before redispatch.
	stderrPath, stopReplacement := afStartWorker(t, env)
	defer stopReplacement()
	afWaitWorkerPulse(t, env, stderrPath)
	assertLiveness("live", true)

	// The crux: redispatch on the ORIGINAL session, not a fresh one. A refusal
	// must print the tool's error text verbatim so the exact
	// "redispatch unavailable: escalation provider not configured" string is
	// visible in the failure output.
	raw = env.MCP.CallTool("daemon", map[string]any{"action": "redispatch", "task_id": task, "model": "gpt-5", "executor": "codex"})
	result := e2eutil.ParseToolResult(t, raw)
	if result.IsError {
		e2eutil.AFLogWorkerStderr(t, stderrPath)
		errText := ""
		if len(result.Content) > 0 {
			errText = result.Content[0].Text
		}
		t.Fatalf("redispatch refused on the ORIGINAL MCP session (started before daemon.db existed); tool error text=%q; raw result=%s", errText, raw)
	}
	if status := e2eutil.ToolObject(t, raw)["status"]; status != "redispatched" {
		t.Fatalf("redispatch status=%v; raw result=%s", status, raw)
	}
	t.Logf("redispatch on original session succeeded: %s", raw)
}
