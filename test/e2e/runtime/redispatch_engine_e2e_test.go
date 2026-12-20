package runtime

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestRedispatchWithoutExecutorRunsRecordedEngineE2E proves the engine round trip:
// a gate-unavailable escalation records the engine of the escalated run, and a
// redispatch with NO executor argument puts that recorded engine back on the new
// queue row so the redispatched attempt actually reaches the executor.
//
// It is end to end through the real weft-local plugin and a real worker: the
// engine travels worker -> plugin escalation outbox -> daemon.db escalation ->
// redispatch -> task_queue payload -> lease -> engine registry. The only stubbed
// piece is the fake codex work generator (the shared local-worker harness).
//
// It is a NEW top-level test rather than another runGatePolicyE2E arm because
// that helper's subject is the gate-unavailable POLICY arms and their audit row;
// bolting redispatch, engine carry-through and executor-invocation counting onto
// it would make one test assert two unrelated contracts, and it is one of the
// two known-intermittent escalation-timing tests in this package.
func TestRedispatchWithoutExecutorRunsRecordedEngineE2E(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)

	// A closed port: the review plugin's endpoint refuses every connection, so
	// the llm_review gate is GATE_UNAVAILABLE and the default (absent
	// on_unavailable) policy escalates.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(env.Root, ".weft", "plugins", "deadjudge")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"name":"deadjudge","version":"0.1.0","transport":"http","endpoint":"http://%s","components":{"review":{"enabled":true,"handles_gate_types":["llm_review"],
		"config":{"review_kind_by_type":{"llm_review":["change"]}}}}}`, address)
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}

	project := env.CreateProject(t, "redispatch engine")
	task := env.CreateTask(t, project, "gate unavailable redispatch", "LOCAL_WORKER_SUCCESS")
	// A tier-1 process.yaml routes the run through the workflow runner; the
	// llm_review binding is unavailable (dead endpoint) and on_unavailable is
	// absent, so the workflow escalates.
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
   gate: llm_review
gates:
  llm_review: {}
`
	if err := os.WriteFile(filepath.Join(env.Root, ".weft", "process.yaml"), []byte(workflow), 0600); err != nil {
		t.Fatal(err)
	}
	env.EnqueueTask(t, task, "codex")

	env.StartWorker(t)
	env.WaitForTask(t, task, func(task e2eutil.DBTask) bool { return task.Status == "escalated" }, 10*time.Second)
	// Regression: on the default tmpdir worker the escalation publishes the
	// workspace path, which must never carry the private lease token, or the
	// terminal report is refused and the task never escalates.
	var kind string
	if err := env.DB.QueryRow(`SELECT COALESCE(external_effect_recovery_workspace_kind,'') FROM task_queue WHERE task_id=?`, task).Scan(&kind); err != nil || kind != "tmpdir" {
		t.Fatalf("escalated run's workspace kind = %q, want tmpdir: %v", kind, err)
	}

	// HOP 1-4: the escalation must record the engine of the escalated run.
	daemonDB := filepath.Join(env.Root, ".weft", "daemon.db")
	e2eutil.AFWaitEscalationsWithin(t, daemonDB, task, 1, 5*time.Second)
	esc := e2eutil.OpenCapstoneDBReadOnly(t, daemonDB)
	var metadata string
	if err := esc.QueryRow("SELECT metadata_json FROM "+e2eutil.EscalationHistoryTable+" WHERE task_id=?", task).Scan(&metadata); err != nil {
		t.Fatal(err)
	}
	var meta map[string]string
	if err := json.Unmarshal([]byte(metadata), &meta); err != nil {
		t.Fatalf("escalation metadata not JSON: %v: %s", err, metadata)
	}
	if meta["engine"] != "codex" {
		t.Fatalf("escalation metadata engine = %q, want codex; metadata=%s", meta["engine"], metadata)
	}
	t.Logf("escalation recorded engine=%q model=%q; metadata_json=%s", meta["engine"], meta["model"], metadata)

	// The first attempt must have reached the engine before we redispatch.
	env.WaitForExecLogLines(t, 1, 5*time.Second)

	// HOP 5-6: redispatch with NO executor. The recorded engine is put back on
	// the new queue row.
	raw := env.MCP.CallTool("daemon", map[string]any{"action": "redispatch", "task_id": task, "model": "gpt-5"})
	result := e2eutil.ParseToolResult(t, raw)
	if result.IsError {
		errText := ""
		if len(result.Content) > 0 {
			errText = result.Content[0].Text
		}
		t.Fatalf("redispatch with no executor refused: %q; raw=%s", errText, raw)
	}
	if status := e2eutil.ToolObject(t, raw)["status"]; status != "redispatched" {
		t.Fatalf("redispatch status=%v; raw=%s", status, raw)
	}

	// HOP 5: the NEWEST queue row must carry the first attempt's engine.
	requiredEngine := newestQueueRequiredEngine(t, env, task)
	if requiredEngine != "codex" {
		t.Fatalf("redispatched queue row required_engine = %q, want codex (the first attempt's engine)", requiredEngine)
	}
	t.Logf("redispatched queue row required_engine=%q", requiredEngine)

	// HOP 7: the redispatched attempt must actually REACH the executor — a second
	// engine invocation, not merely "no error". (The dead judge is still dead, so
	// the second attempt escalates too; the assertion is that it ran.)
	env.WaitForExecLogLines(t, 2, e2eutil.WorkerTerminalTimeout)
}

// newestQueueRequiredEngine reads required_engine from the most recently
// inserted task_queue row for the task.
func newestQueueRequiredEngine(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) string {
	t.Helper()
	var raw []byte
	if err := env.DB.QueryRow("SELECT task_spec FROM task_queue WHERE task_id=? ORDER BY rowid DESC LIMIT 1", task).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		RequiredEngine string `json:"required_engine"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("queue task_spec not JSON: %v: %s", err, raw)
	}
	return payload.RequiredEngine
}
