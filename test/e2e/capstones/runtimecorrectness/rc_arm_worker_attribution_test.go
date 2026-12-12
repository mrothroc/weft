//go:build darwin || linux

package runtimecorrectness

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// rcArmWorkerFailPauseAttribution pins release item 4075: when a worker fails a
// task (task -> blocked) and when a worker pauses/escalates a task (task ->
// escalated), the durable status history must attribute the transition to the
// worker's own identity. Before the fix the worker bridge called the task
// service without a ChangedBy, so the transition was recorded as "system".
//
// Both cases drive a real `weft worker start` process with the shared fake codex
// and read the transition back through `tasks list_status_history` as CLI JSON.
// The assertion compares the row's changed_by to the worker id read from the
// runtime registry of the worker this test started.
func rcArmWorkerFailPauseAttribution(t *testing.T, binary string) {
	t.Run("engine_failure_is_blocked_and_attributed", func(t *testing.T) {
		env := e2eutil.NewLocalWorkerEnvWithBinary(t, binary, 10*time.Millisecond, e2eutil.WorkerConfigYAML())
		env.WriteSingleStageWorkflow(t)
		project := env.CreateProject(t, "rc fail attribution")
		// The fake codex fails on this description, so the worker settles the task
		// through its fail path.
		task := env.CreateTask(t, project, "rc failing engine", "LOCAL_WORKER_FAIL")
		env.EnqueueTask(t, task, "codex")
		rcStartWorker(t, binary, env)
		env.WaitForTask(t, task, func(row e2eutil.DBTask) bool { return row.Status == "blocked" }, e2eutil.WorkerTerminalTimeout)
		rcAssertAttributedTransition(t, binary, env, task, "blocked")
	})

	t.Run("pause_escalation_is_attributed", func(t *testing.T) {
		env := e2eutil.NewLocalWorkerEnvWithBinary(t, binary, 10*time.Millisecond, e2eutil.WorkerConfigYAML())
		// A gate whose provider is a project-local plugin pointing at a dead
		// address, with no on_unavailable policy, is the documented default:
		// escalate. That makes the worker pause the task (task -> escalated).
		rcWrite(t, filepath.Join(env.Root, ".weft", "process.yaml"), rcEscalationWorkflow, 0600)
		rcInstallDeadReview(t, env.Root)
		project := env.CreateProject(t, "rc pause attribution")
		task := env.CreateTask(t, project, "rc escalating engine", "LOCAL_WORKER_SUCCESS")
		env.EnqueueTask(t, task, "codex")
		rcStartWorker(t, binary, env)
		env.WaitForTask(t, task, func(row e2eutil.DBTask) bool { return row.Status == "escalated" }, e2eutil.WorkerTerminalTimeout)
		rcAssertAttributedTransition(t, binary, env, task, "escalated")
	})
}

func rcStartWorker(t *testing.T, binary string, env *e2eutil.LocalWorkerEnv) {
	t.Helper()
	// AFStartWorkerWithBinary registers its own stop barrier; it puts the worker
	// and every descendant in one process group so the plugin and engine cannot
	// outlive the test root.
	e2eutil.AFStartWorkerWithBinary(t, binary, env.Root,
		e2eutil.BuildTestEnv(env.Home, env.DBPath,
			"PATH="+env.PathEnv,
			"E2E_ENGINE_EXEC_LOG="+env.ExecLog,
			"E2E_ENGINE_SLEEP_SECS="+env.SleepValue))
}

func rcAssertAttributedTransition(t *testing.T, binary string, env *e2eutil.LocalWorkerEnv, taskID, wantStatus string) {
	t.Helper()
	workerID := rcWorkerID(t, env)
	cliEnv := e2eutil.BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv, "WEFT_LOG_LEVEL=ERROR")
	rows := rcStatusHistory(t, binary, env.Root, env.DBPath, cliEnv, taskID)
	row := rcOneTransition(t, rows, wantStatus)
	if row.ChangedBy != workerID {
		t.Errorf("status history %s -> %s changed_by=%q, want the started worker %q (the bug recorded it as %q)",
			row.OldStatus, row.NewStatus, row.ChangedBy, workerID, "system")
	}
	if row.ChangedBy == "system" {
		t.Errorf("status history %s -> %s was attributed to %q instead of the worker", row.OldStatus, row.NewStatus, "system")
	}
	t.Logf("worker=%s attributed %s -> %s changed_by=%s reason=%q", workerID, row.OldStatus, row.NewStatus, row.ChangedBy, row.ChangeReason)
}

// rcEscalationWorkflow binds an unreachable review gate with no on_unavailable
// policy, so the worker's escalation path (not the fail path) settles the task.
const rcEscalationWorkflow = `process: {name: rc-pause}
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

// rcInstallDeadReview installs a project-local review plugin whose HTTP endpoint
// is refused, so llm_review is evaluated as unavailable.
func rcInstallDeadReview(t *testing.T, root string) {
	t.Helper()
	manifest := fmt.Sprintf(`{"name":"deadjudge","version":"0.1.0","transport":"http","endpoint":"http://%s","components":{"review":{"enabled":true,"handles_gate_types":["llm_review"],
	"config":{"review_kind_by_type":{"llm_review":["change"]}}}}}`, "127.0.0.1:1")
	rcWrite(t, filepath.Join(root, ".weft", "plugins", "deadjudge", "plugin.yaml"), manifest, 0600)
}
