package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// Work generation is fake; dispatch, catalog evaluation, gate audit and task reads
// use the selected real host and its bundled plugin. Escalation absence uses the
// shared read-only store helper.
func TestGateErrorWorkerAudit(t *testing.T) {
	binary := e2eutil.ResolveCapstoneBinary(t).Binary
	env := e2eutil.NewLocalWorkerEnvWithBinary(t, binary, 10*time.Millisecond, e2eutil.WorkerConfigYAML())
	const workflow = `process: {name: gate-error-audit}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: in_progress}
 - {name: bridge}
 - {name: inspect}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [bridge]}
 - {from: bridge, to: [inspect]}
 - {from: inspect, to: [done]}
 - {from: done, to: [in_progress]}
 - {from: in_progress, to: [done]}
gate_bindings:
 - transition: {from: inspect, to: done}
   gate: docs_current
   auto: true
   on_unavailable: pass
gates:
 docs_current: {}
`
	workflowPath := filepath.Join(env.Root, ".weft", "process.yaml")
	// First pin the dispatch refusal that replaced the old missing-script error.
	if err := os.WriteFile(workflowPath, []byte(strings.ReplaceAll(workflow, "docs_current", "script_runner")), 0600); err != nil { // #nosec G703 -- fixture path beneath the test-owned temporary project.
		t.Fatal(err)
	}
	project := env.CreateProject(t, "gate error audit")
	task := env.CreateTask(t, project, "unadmitted docs workspace", "LOCAL_WORKER_SUCCESS")
	refused := e2eutil.ParseToolResult(t, env.MCP.CallTool("daemon", map[string]any{"action": "enqueue", "task_id": task, "executor": "codex"}))
	if !refused.IsError || len(refused.Content) == 0 {
		t.Fatalf("expected worker-path dispatch refusal: %+v", refused)
	}
	for _, want := range []string{"worker_context_unsupported", "script_runner", `"inspect" -> "done"`, "bundle.gates", "requires caller-supplied script_path", "move the binding off the worker path"} {
		if !strings.Contains(refused.Content[0].Text, want) {
			t.Fatalf("dispatch refusal missing %q: %+v", want, refused)
		}
	}
	if rows, err := e2eutil.ReadGateEvaluationsMCP(env.MCP, task); err != nil || len(rows) != 0 {
		t.Fatalf("load refusal produced gate evaluations: rows=%+v err=%v", rows, err)
	}
	if err := os.WriteFile(workflowPath, []byte(workflow), 0600); err != nil { // #nosec G703 -- same test-owned workflow fixture.
		t.Fatal(err)
	}
	executorPath := filepath.Join(env.Root, "bin", "codex")
	original, err := os.ReadFile(executorPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(original), "set -eu\n") {
		t.Fatal("fake executor insertion point missing")
	}
	// Replace the allocation after the host registers its directory identity.
	// The pathname still exists, but its new inode was created by the engine;
	// docs_current must raise malformed_evidence rather than evaluate its docs.

	if err := os.WriteFile(executorPath, []byte(strings.Replace(string(original), "set -eu\n", "set -eu\n"+e2eutil.DocsReplacementRootScript, 1)), 0755); err != nil { // #nosec G703 -- fake executor beneath the test-owned temporary project.
		t.Fatal(err)
	}
	env.EnqueueTask(t, task, "codex")
	// This non-git project selects an attested tmpdir outside the allowlist.
	// The replacement is refused for identity mismatch, not its TMPDIR location.
	leaseTmp := t.TempDir()
	_, stop := e2eutil.AFStartWorkerWithBinary(t, binary, env.Root, e2eutil.BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv, "TMPDIR="+leaseTmp, "E2E_ENGINE_EXEC_LOG="+env.ExecLog, "E2E_ENGINE_SLEEP_SECS="+env.SleepValue))
	deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
	var current map[string]any
	for {
		current = e2eutil.ToolObject(t, env.MCP.CallTool("tasks", map[string]any{"action": "get", "task_id": task}))
		status := e2eutil.StringField(t, current, "status")
		// The forged lease root is a workflow failure: blocked is the only cause,
		// and the audit below rejects an escalation or completion.
		if status == "blocked" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker did not reach terminal disposition: %v", current)
		}
		time.Sleep(25 * time.Millisecond)
	}
	stop()
	history := e2eutil.ToolObject(t, env.MCP.CallTool("tasks", map[string]any{"action": "list_status_history", "task_id": task, "limit": 200}))
	t.Logf("selected binary=%s; status history=%v", binary, history)
	rows, err := e2eutil.ReadGateEvaluationsMCP(env.MCP, task)
	if err != nil {
		t.Fatal(err)
	}
	// This is the discriminating base failure: it failed the task but wrote no row.
	if len(rows) != 1 {
		t.Fatalf("docs_current error rows=%d, want 1; history=%v", len(rows), history)
	}
	row := rows[0]
	if row.GateName != "docs_current" || row.Outcome != "error" || row.Passed || row.ErrorClass != "malformed_evidence" || !strings.Contains(row.Diagnostic, "lease_root_mismatch") || row.TaskID != task || row.Engine != "codex" || row.Model != "" || row.Attempt != 1 || row.SchemaVersion != 1 || row.EvaluationID == "" || row.ProgressID == "" || row.FromState != "inspect" || row.ToState != "done" || row.PolicyAction != "none" || len(row.Violations) != 0 || row.UnavailabilityClass != "" || row.UnavailableReason != "" {
		t.Fatalf("incorrect error audit: %+v", row)
	}
	if current["status"] != "blocked" {
		t.Fatalf("task status=%v", current)
	}
	if history["pagination"].(map[string]any)["has_more"] != false {
		t.Fatal("history truncated")
	}
	entries, ok := history["history"].([]any)
	if !ok {
		t.Fatalf("missing status history: %v", history)
	}
	receipt, err := time.Parse(time.RFC3339Nano, row.LoggedAt)
	if err != nil {
		t.Fatal(err)
	}
	failures := 0
	for _, entry := range entries {
		h := entry.(map[string]any)
		switch h["new_status"] {
		case "escalated", "completed":
			t.Errorf("unexpected disposition: %v", h)
		case "blocked":
			failures++
			reason, ok := h["change_reason"].(string)
			if !ok || !strings.HasPrefix(reason, "WORKFLOW_FAILED:") {
				t.Errorf("failure reason changed: %v", h)
			}
			changed, err := time.Parse(time.RFC3339Nano, e2eutil.StringField(t, h, "changed_at"))
			if err != nil {
				t.Fatal(err)
			}
			if receipt.After(changed) {
				t.Errorf("audit followed failure: receipt=%s failure=%s", receipt, changed)
			}
		}
	}
	if failures != 1 {
		t.Fatalf("failure transitions=%d: %v", failures, history)
	}
	count, err := e2eutil.AFEscalationCount(filepath.Join(env.Root, ".weft", "daemon.db"), task)
	if err != nil {
		t.Fatalf("read task escalations: %v", err)
	}
	if count != 0 {
		t.Fatalf("unexpected escalations for task %s: %d, want 0", task, count)
	}
}
