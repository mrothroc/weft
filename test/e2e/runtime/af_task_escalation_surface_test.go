package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestAFTaskEscalationSurface exercises the shipped construction path. Only the
// executor is stubbed; the worker, unavailable gate and escalation stores are real.
// Budget measurement and baseline/head runs belong to the supervising release lane.
func TestAFTaskEscalationSurface(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	extra := []string{"PATH=" + env.PathEnv, "E2E_ENGINE_EXEC_LOG=" + env.ExecLog, "E2E_ENGINE_SLEEP_SECS=" + env.SleepValue}
	daemonPath := filepath.Join(env.Root, ".weft", "daemon.db")
	absent := func() {
		t.Helper()
		for _, p := range []string{daemonPath, daemonPath + "-wal", daemonPath + "-shm", daemonPath + ".lock"} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("cold read created %s: %v", p, err)
			}
		}
	}
	absent()
	for _, args := range []map[string]any{{"action": "list_escalations"}, {"action": "list_escalations", "task_id": "missing"}} {
		rows := afTaskEscalationRows(t, env.MCP, "tasks", args, "data")
		if len(rows) != 0 {
			t.Fatal(rows)
		}
		absent()
	}
	if rows := afTaskEscalationRows(t, env.MCP, "daemon", map[string]any{"action": "list_escalations"}, "escalations"); len(rows) != 0 {
		t.Fatal(rows)
	}
	if rows := afTaskEscalationRows(t, env.MCP, "worker", map[string]any{"action": "escalations"}, "escalations"); len(rows) != 0 {
		t.Fatal(rows)
	}
	absent()
	project := env.CreateProject(t, "AF task escalation surface")
	task := env.CreateTask(t, project, "unavailable gate", "LOCAL_WORKER_SUCCESS")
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
	env.EnqueueTask(t, task, "codex")
	stderr, stop := e2eutil.AFStartWorkerWithBinary(t, e2eutil.HeadBinary(t, "escalation worker"), env.Root, e2eutil.BuildTestEnv(env.Home, env.DBPath, extra...))
	var durable map[string]any
	deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
	for durable == nil {
		rows := afTaskEscalationRows(t, env.MCP, "worker", map[string]any{"action": "escalations"}, "escalations")
		for _, row := range rows {
			if row["task_id"] == task {
				durable = row
				break
			}
		}
		if durable != nil {
			break
		}
		if time.Now().After(deadline) {
			e2eutil.AFLogWorkerStderr(t, stderr)
			t.Fatal("real worker did not create escalation")
		}
		time.Sleep(25 * time.Millisecond)
	}
	env.WaitForTask(t, task, func(row e2eutil.DBTask) bool { return row.Status == "escalated" }, e2eutil.WorkerTerminalTimeout)
	env.WaitForQueueStatus(t, task, "failed", e2eutil.WorkerTerminalTimeout)
	stop()
	id := e2eutil.StringField(t, durable, "id")
	before := afQueueSnapshot(t, env, task)
	// Sibling subtests keep both baseline discriminators reachable: [] and refusal.
	t.Run("same-session-list", func(t *testing.T) {
		legacy := afTaskEscalationRows(t, env.MCP, "daemon", map[string]any{"action": "list_escalations"}, "escalations")
		if len(legacy) != 1 || !reflect.DeepEqual(legacy[0], durable) {
			t.Fatalf("daemon compatibility read = %v, want %v", legacy, durable)
		}
		stdout, stderr, err := e2eutil.RunCLIInDirWithEnv(t, env.DBPath, env.Root, extra, "worker", "escalations")
		if err != nil {
			t.Fatalf("worker CLI list: %v %s", err, stderr)
		}
		var worker struct {
			Escalations []map[string]any `json:"escalations"`
			Count       int              `json:"count"`
		}
		if err := json.Unmarshal([]byte(stdout), &worker); err != nil || worker.Count != 1 || !reflect.DeepEqual(worker.Escalations, legacy) {
			t.Fatalf("worker CLI inbox = %s, want %v: %v", stdout, legacy, err)
		}
		rows := afTaskEscalationRows(t, env.MCP, "tasks", map[string]any{"action": "list_escalations", "task_id": task}, "data")
		if len(rows) != 1 || rows[0]["id"] != id || !reflect.DeepEqual(rows[0]["metadata"], durable["metadata"]) {
			t.Fatalf("task surface did not expose daemon record: %v, want %v", rows, durable)
		}
		stdout, stderr, err = e2eutil.RunCLIInDirWithEnv(t, env.DBPath, env.Root, extra, "tasks", "list_escalations", "--task-id", task)
		if err != nil {
			t.Fatalf("CLI list: %v %s", err, stderr)
		}
		var body struct {
			Data []map[string]any `json:"data"`
		}
		if err = json.Unmarshal([]byte(stdout), &body); err != nil {
			t.Fatalf("CLI JSON: %v: %s", err, stdout)
		}
		if len(body.Data) != 1 || body.Data[0]["id"] != id {
			t.Fatalf("CLI list: %s", stdout)
		}
	})
	t.Run("resolve", func(t *testing.T) {
		const answer = "Reviewed the unavailable gate; keep the task paused for manual follow-up"
		got := e2eutil.ToolObject(t, env.MCP.CallTool("tasks", map[string]any{"action": "resolve_escalation", "escalation_id": id, "answer": answer}))
		if got["id"] != id || got["answer"] != answer || got["resolved_by"] != "operator" || got["resolved_at"] == nil {
			t.Fatalf("resolution=%v", got)
		}
		if rows := afTaskEscalationRows(t, env.MCP, "tasks", map[string]any{"action": "list_escalations", "task_id": task}, "data"); len(rows) != 0 {
			t.Fatal(rows)
		}
		if rows := afTaskEscalationRows(t, env.MCP, "daemon", map[string]any{"action": "list_escalations"}, "escalations"); len(rows) != 0 {
			t.Fatal(rows)
		}
		fresh := e2eutil.StartMCPWithBinary(t, e2eutil.HeadBinary(t, "fresh escalation MCP"), env.DBPath, env.Root, extra...)
		if rows := afTaskEscalationRows(t, fresh, "tasks", map[string]any{"action": "list_escalations", "task_id": task}, "data"); len(rows) != 0 {
			t.Fatal(rows)
		}
		db := e2eutil.OpenCapstoneDB(t, daemonPath)
		var savedAnswer, actor, resolved string
		if err := db.QueryRow("SELECT answer, resolved_by, resolved_at FROM "+e2eutil.EscalationHistoryTable+" WHERE id=?", id).Scan(&savedAnswer, &actor, &resolved); err != nil {
			t.Fatal(err)
		}
		if savedAnswer != answer || actor != "operator" || resolved == "" {
			t.Fatalf("durable resolution: %q %q %q", savedAnswer, actor, resolved)
		}
		if env.GetTask(t, task).Status != "escalated" || afQueueSnapshot(t, env, task) != before {
			t.Fatal("record resolution changed task or queue")
		}
	})
}

func afTaskEscalationRows(t *testing.T, mcp *e2eutil.MCPSession, tool string, args map[string]any, key string) []map[string]any {
	t.Helper()
	body := e2eutil.ToolObject(t, mcp.CallTool(tool, args))
	raw, err := json.Marshal(body[key])
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	if err = json.Unmarshal(raw, &rows); err != nil || rows == nil {
		t.Fatalf("invalid %s list: %s %v", key, raw, err)
	}
	return rows
}
