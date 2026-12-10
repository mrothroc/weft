//go:build unix

package refactorc

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// queueLeaseState is the boundary observation for a pool lease: the row's state
// and the finite expiry that makes an unacknowledged lease recoverable.
type queueLeaseState struct {
	status      string
	expiresAt   string
	hasExpiry   bool
	generation  int
	taskStatus  string
	rowPresent  bool
	terminalRow bool
}

func readQueueLease(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) queueLeaseState {
	t.Helper()
	var state queueLeaseState
	var expires *string
	var generation int
	var taskStatus *string
	err := env.DB.QueryRow(`SELECT q.status, q.lease_expires_at, q.lease_generation, t.status
		FROM task_queue q LEFT JOIN tasks t ON t.id=q.task_id
		WHERE q.task_id=? ORDER BY q.rowid DESC LIMIT 1`, task).Scan(&state.status, &expires, &generation, &taskStatus)
	if err != nil {
		return state
	}
	state.rowPresent = true
	state.generation = generation
	if expires != nil {
		state.expiresAt, state.hasExpiry = *expires, true
	}
	if taskStatus != nil {
		state.taskStatus = *taskStatus
	}
	state.terminalRow = state.status == "completed" || state.status == "failed"
	return state
}

// TestRefactorC_WorkerShutdownMidAttemptLeavesLeaseRecoverable pins the
// settlement boundary: when the worker daemon is shut down MID-ATTEMPT through
// the real CLI (`weft worker stop <id>`, which sends an identity-verified
// SIGTERM to that worker's PID only), the pool lease is not acknowledged. The
// worker drains while its weft-local plugin child stays alive to receive the
// shutdown RPCs, so a defect that acks the lease during shutdown would be
// observable. The task_queue row stays `leased` with its finite expiry intact —
// the acquisition predicate reclaims a row whose `lease_expires_at` has passed —
// and the task is NOT marked completed. A daemon exit must never ack work it did
// not finish.
//
// A process-GROUP stop cannot test this property: the shared harness's stop
// SIGTERMs the whole group, which kills the plugin in the same instant the
// worker dies. The worker's shutdown path then never runs, and a mutation that
// makes the plugin's lease-lost handler sweep the row to `completed` survives.
// The harness stop is therefore kept only as a cleanup backstop after the CLI
// shutdown has already drained the worker.
//
// The positive control is a normally completed attempt on another task: it must
// reach a terminal queue row and a completed task, so "leased" below is a
// genuine mid-attempt state and not a row the worker never touched.
//
// On the reclaim step: the worker's lease window is the daemon scheduler's
// `defaultSchedulerLeaseTTL` (5 * time.Minute, plugins/weft-local/pluginserver/
// bridge_daemon_scheduler.go), and no supported config or environment key
// shortens it (the worker config carries executors and poll/backoff only). The
// test therefore does not wait for expiry; it asserts the finite expiry that
// makes the row reclaimable and leaves the reclaim timing to the existing
// queue_reap / queue_acquisition tests.
func TestRefactorC_WorkerShutdownMidAttemptLeavesLeaseRecoverable(t *testing.T) {
	// A long engine sleep holds the attempt open across the shutdown; a settled
	// task would let the test observe a terminal row and prove nothing.
	env := e2eutil.NewLocalWorkerEnv(t, 30*time.Second)
	env.WriteSingleStageWorkflow(t)

	project := env.CreateProject(t, "refactor c shutdown")
	killed := env.CreateTask(t, project, "killed mid attempt", "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, killed, "codex")

	// One isolated environment for both the start and the stop, so the worker this
	// test starts is exactly the worker the stop resolves in the private runtime
	// registry (Env=workerEnv below), never anything outside this test.
	workerEnv := e2eutil.BuildTestEnv(env.Home, env.DBPath,
		"PATH="+env.PathEnv,
		"E2E_ENGINE_EXEC_LOG="+env.ExecLog,
		"E2E_ENGINE_SLEEP_SECS="+env.SleepValue,
	)
	_, stop := e2eutil.AFStartWorkerWithBinary(t, e2eutil.HeadBinary(t, "refactor C shutdown worker"), env.Root, workerEnv)

	// Readiness is a real mid-attempt signal, never a sleep: the queue row must
	// be leased AND the engine must have started.
	env.WaitForQueueStatus(t, killed, "leased", e2eutil.WorkerTerminalTimeout)
	env.WaitForExecLogLines(t, 1, e2eutil.WorkerTerminalTimeout)

	midAttempt := readQueueLease(t, env, killed)
	if !midAttempt.rowPresent || midAttempt.status != "leased" || !midAttempt.hasExpiry || midAttempt.taskStatus == "completed" {
		t.Fatalf("fixture did not reach a leased mid-attempt row: %+v", midAttempt)
	}

	// Real daemon shutdown through the CLI, scoped to THIS worker by its id:
	// `weft worker stop <id>` sends an identity-verified SIGTERM to the worker
	// PID, so the worker drains while its plugin child stays up. `--all` is
	// deliberately NOT used: a worker-id stop is the only form that cannot signal
	// anything outside this test's private runtime registry.
	workersDir := e2eutil.WorkerRuntime(t, env.Home, workerEnv).Workers()
	cleanWorkersDir, cleanHome := filepath.Clean(workersDir), filepath.Clean(env.Home)
	if cleanWorkersDir != cleanHome && !strings.HasPrefix(cleanWorkersDir, cleanHome+string(os.PathSeparator)) {
		t.Fatalf("worker runtime registry %q is not inside the test HOME %q", cleanWorkersDir, cleanHome)
	}
	entries, err := os.ReadDir(workersDir)
	if err != nil {
		t.Fatalf("read worker runtime registry %s: %v", workersDir, err)
	}
	var workerIDs []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			workerIDs = append(workerIDs, strings.TrimSuffix(entry.Name(), ".json"))
		}
	}
	if len(workerIDs) != 1 {
		t.Fatalf("worker runtime registry %s holds %d entries %v, want exactly the one worker this test started", workersDir, len(workerIDs), workerIDs)
	}
	workerID := workerIDs[0]

	stopCmd := exec.Command(e2eutil.HeadBinary(t, "refactor C worker stop"), "worker", "stop", workerID) // #nosec G204 -- the test-verified host binary and a test-discovered worker id.
	stopCmd.Dir, stopCmd.Env = env.Root, workerEnv
	stopOutput, err := stopCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("weft worker stop %s: %v\n%s", workerID, err, stopOutput)
	}
	t.Logf("weft worker stop %s: %s", workerID, stopOutput)
	if !strings.Contains(string(stopOutput), workerID) {
		t.Fatalf("weft worker stop output does not name worker %s: %s", workerID, stopOutput)
	}
	// The runtime-registry entry that AFStartWorkerWithBinary waits for on boot
	// is the worker's liveness signal; removal of THIS worker's entry is its
	// exit signal.
	entryPath := filepath.Join(workersDir, workerID+".json")
	deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
	for {
		if _, statErr := os.Stat(entryPath); os.IsNotExist(statErr) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker %s for task %s did not exit (registry entry %s still present) within %s after weft worker stop", workerID, killed, entryPath, e2eutil.WorkerTerminalTimeout)
		}
		time.Sleep(25 * time.Millisecond)
	}
	// The harness stop is a cleanup backstop; the worker has already exited.
	stop()

	after := readQueueLease(t, env, killed)
	if !after.rowPresent {
		t.Fatalf("worker shutdown deleted the leased queue row instead of leaving it recoverable")
	}
	if after.terminalRow || after.taskStatus == "completed" {
		t.Fatalf("worker shutdown ACKED an unfinished attempt: %+v", after)
	}
	if after.status != "leased" {
		t.Fatalf("lease not left recoverable after shutdown: status=%q want leased", after.status)
	}
	if !after.hasExpiry || after.expiresAt == "" {
		t.Fatalf("recoverable lease has no finite expiry: %+v", after)
	}
	if after.generation < midAttempt.generation {
		t.Fatalf("lease generation regressed across shutdown: before=%d after=%d", midAttempt.generation, after.generation)
	}

	// Positive control: a fresh worker completes a different task normally, so
	// the leased row above is not the result of a daemon that never worked. The
	// control worker runs with no engine sleep, so it is a fast normal
	// completion rather than a second long attempt.
	_, stopControl := e2eutil.AFStartWorkerWithBinary(t, e2eutil.HeadBinary(t, "refactor C control worker"), env.Root, e2eutil.BuildTestEnv(env.Home, env.DBPath,
		"PATH="+env.PathEnv,
		"E2E_ENGINE_EXEC_LOG="+env.ExecLog,
		"E2E_ENGINE_SLEEP_SECS=0",
	))
	t.Cleanup(stopControl)
	control := env.CreateTask(t, project, "control attempt", "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, control, "codex")
	env.WaitForQueueStatus(t, control, "completed", e2eutil.WorkerTerminalTimeout)
	env.WaitForTask(t, control, func(row e2eutil.DBTask) bool { return row.Status == "completed" }, e2eutil.WorkerTerminalTimeout)
	controlState := readQueueLease(t, env, control)
	if !controlState.terminalRow || controlState.taskStatus != "completed" {
		t.Fatalf("positive control did not complete: %+v", controlState)
	}
}
