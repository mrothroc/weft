package runtime

import (
	_ "modernc.org/sqlite"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

const workerLeaseTimeout = 15 * time.Second

func TestLocalWorkerE2E_EnqueueLeaseExecuteComplete(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 250*time.Millisecond)
	env.WriteSingleStageWorkflow(t)
	env.StartWorker(t)

	projectID := env.CreateProject(t, "Local Worker Complete")
	taskID := env.CreateTask(t, projectID, "complete task", "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, taskID, "codex")

	// "leased" is a transient queue state; poll for "reached at least leased"
	// (leased or the terminal "completed") rather than an exact transient match
	// to avoid the poll-interval race under suite contention. See the detailed
	// note in TestLocalWorkerE2E_EnqueueLeaseExecuteFail.
	env.WaitForQueueStatusIn(t, taskID, workerLeaseTimeout, "leased", "completed")

	task := env.WaitForTask(t, taskID, func(task e2eutil.DBTask) bool {
		return task.ClaimedBy != "" && (task.Status == "claimed" || task.Status == "in_progress")
	}, workerLeaseTimeout)
	if !strings.HasPrefix(task.ClaimedBy, "worker-") {
		t.Fatalf("claimed_by = %q, want worker-*", task.ClaimedBy)
	}

	env.WaitForQueueStatus(t, taskID, "completed", e2eutil.WorkerTerminalTimeout)
	task = env.WaitForTask(t, taskID, func(task e2eutil.DBTask) bool {
		return task.Status == "completed"
	}, e2eutil.WorkerTerminalTimeout)
	if task.ClaimedBy != "" {
		t.Fatalf("claimed_by = %q, want cleared on completion", task.ClaimedBy)
	}
}

func TestLocalWorkerE2E_EnqueueLeaseExecuteFail(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 250*time.Millisecond)
	env.WriteSingleStageWorkflow(t)
	_, stopWorker := afStartWorker(t, env)

	projectID := env.CreateProject(t, "Local Worker Fail")
	taskID := env.CreateTask(t, projectID, "fail task", "LOCAL_WORKER_FAIL")
	env.EnqueueTask(t, taskID, "codex")

	// The queue row advances pending -> leased -> failed. "leased" is a
	// transient state the fast-failing fake codex can pass through in well
	// under the 25ms poll interval, so polling for an *exact* "leased" match
	// races and intermittently misses the window under suite contention.
	// Synchronize on the actual transition instead: wait until the row has
	// reached at least "leased" (leased or the terminal "failed"), then on the
	// sticky terminal "failed". The storage layer only moves a row to "failed"
	// from "leased" (UpdateStatus requires status='leased'), so observing
	// "failed" is itself conclusive proof the row was leased and executed.
	env.WaitForQueueStatusIn(t, taskID, workerLeaseTimeout, "leased", "failed")
	env.WaitForQueueStatus(t, taskID, "failed", e2eutil.WorkerTerminalTimeout)

	// An ordinary engine failure selects Fail once: the queue is failed,
	// the task is blocked, and no escalation is created.
	env.WaitForTask(t, taskID, func(task e2eutil.DBTask) bool {
		return task.Status == "blocked"
	}, e2eutil.WorkerTerminalTimeout)

	// Join the worker before checking the final outcome and absent escalation.
	stopWorker()
	env.WaitForQueueStatus(t, taskID, "failed", e2eutil.WorkerTerminalTimeout)
	task := env.GetTask(t, taskID)
	if task.Status != "blocked" {
		t.Fatalf("task status = %q, want blocked on engine failure", task.Status)
	}
	if task.ClaimedBy != "" {
		t.Fatalf("claimed_by = %q, want cleared on failure", task.ClaimedBy)
	}
	escalations, err := e2eutil.AFEscalationCount(
		filepath.Join(env.Root, ".weft", "daemon.db"), taskID,
	)
	if err != nil {
		t.Fatalf("read escalations: %v", err)
	}
	if escalations != 0 {
		t.Fatalf("escalation rows = %d, want 0 on engine failure", escalations)
	}
}

func TestLocalWorkerE2E_ProcessesQueuedTasksSequentially(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 350*time.Millisecond)
	env.WriteSingleStageWorkflow(t)
	env.StartWorker(t)

	projectID := env.CreateProject(t, "Local Worker Sequential")
	taskIDs := []string{
		env.CreateTask(t, projectID, "seq task 1", "LOCAL_WORKER_SEQ_1"),
		env.CreateTask(t, projectID, "seq task 2", "LOCAL_WORKER_SEQ_2"),
		env.CreateTask(t, projectID, "seq task 3", "LOCAL_WORKER_SEQ_3"),
	}

	for _, taskID := range taskIDs {
		env.EnqueueTask(t, taskID, "codex")
	}

	for _, taskID := range taskIDs {
		env.WaitForQueueStatus(t, taskID, "completed", e2eutil.WorkerTerminalTimeout)
		env.WaitForTask(t, taskID, func(task e2eutil.DBTask) bool {
			return task.Status == "completed"
		}, e2eutil.WorkerTerminalTimeout)
	}

	lines := env.WaitForExecLogLines(t, 6, e2eutil.WorkerTerminalTimeout)
	active := 0
	maxActive := 0
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			t.Fatalf("malformed exec log line: %q", line)
		}
		switch fields[0] {
		case "start":
			active++
			if active > maxActive {
				maxActive = active
			}
		case "end":
			active--
		default:
			t.Fatalf("unexpected exec log line: %q", line)
		}
		if active < 0 {
			t.Fatalf("execution log underflow after line %q", line)
		}
	}
	if active != 0 {
		t.Fatalf("active executions = %d, want 0", active)
	}
	if maxActive != 1 {
		t.Fatalf("max concurrent executions = %d, want 1", maxActive)
	}
}
