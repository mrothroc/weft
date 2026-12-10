//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type schedulerOwnedHoldingEngine struct{ ready func() error }

func (e schedulerOwnedHoldingEngine) Execute(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	if err := e.ready(); err != nil {
		return gate.StageOutput{}, err
	}
	<-ctx.Done()
	return gate.StageOutput{}, ctx.Err()
}

// Only the parent test starts this worker, with an explicit private store. No
// installed weft binary, worker registry or operator runtime is consulted.
func TestSchedulerProducer_OwnedWorkerHelper(t *testing.T) {
	// AC 9 legacy control: only an undeclared grant may be restored by
	// expiry. Declared unknown grants are covered by the retained-hold tests.

	root := os.Getenv("WEFT_SCHEDULER_OWNED_TEST_ROOT")
	if root == "" {
		return
	}
	schedulerPrivateHome(t)
	store, err := sqlite.New(filepath.Join(root, "test.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close helper store: %v", err)
		}
	}()
	f := &redispatchFixture{store: store}
	backend, lease := schedulerExpiryWorker(t, f, os.Getenv("SCHEDULER_OWNED_TEST_WORKSPACE_KIND"))
	b := &schedulerExecutionBridge{b: backend}
	engine := schedulerOwnedHoldingEngine{ready: func() error { return json.NewEncoder(os.Stdout).Encode(lease) }}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	_, err = schedulerRunLease(ctx, schedulerExecutionRunner(t, b, engine, nil, root), b, lease)
	t.Fatalf("owned worker returned instead of being killed: %v", err)
}

func TestSchedulerProducer_KilledWorkerRecovery(t *testing.T) {
	testEffectExpiryVariants(t, testSchedulerKilledWorkerRecovery)
}

func testSchedulerKilledWorkerRecovery(t *testing.T, nonManaged bool) {
	f := newRedispatchFixture(t)
	task := f.createTask(t, "owned worker crash")
	h := newSchedulerHostFixture(t, f)
	if err := h.producer(t).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// #nosec G702 -- re-exec this go-test-built binary with fixed argv; no shell or caller-selected executable.
	cmd := exec.Command(binary, "-test.run=^TestSchedulerProducer_OwnedWorkerHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), "WEFT_SCHEDULER_OWNED_TEST_ROOT="+h.root,
		"SCHEDULER_OWNED_TEST_WORKSPACE_KIND="+expiryFixtureWorkspaceKind(nonManaged))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	log := &concurrencyLog{}
	cmd.Stderr = log
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	joined := false
	defer func() {
		if !joined {
			_ = cmd.Process.Kill()
			<-waited
		}
	}()
	ready := make(chan daemonproto.WorkerLeaseResult, 1)
	readError := make(chan error, 1)
	go func() {
		var lease daemonproto.WorkerLeaseResult
		if err := json.NewDecoder(stdout).Decode(&lease); err != nil {
			readError <- err
			return
		}
		ready <- lease
	}()
	var lease daemonproto.WorkerLeaseResult
	select {
	case lease = <-ready:
	case err := <-readError:
		t.Fatalf("worker did not enter engine: %v\n%s", err, log.String())
	case <-time.After(20 * time.Second):
		t.Fatalf("owned worker readiness timeout\n%s", log.String())
	}
	if lease.TaskID != task || lease.Run.RunID == "" {
		t.Fatalf("worker readiness lacks accepted identity: %+v", lease)
	}
	if err = cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-waited:
		joined = true
	case <-time.After(10 * time.Second):
		t.Fatal("SIGKILL did not join owned worker")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("worker did not die by the requested SIGKILL: %v", err)
	}
	// Expiry is advanced only after Wait proves the worker cannot renew. No
	// periodic reaper, repeated pass or wall-clock TTL sleep repairs the claim.
	if _, err = f.store.DB().Exec("UPDATE task_queue SET lease_expires_at=? WHERE run_id=?", timefmt.Format(time.Now().UTC().Add(-time.Minute)), lease.Run.RunID); err != nil {
		t.Fatal(err)
	}
	cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
	if err = cold.producer(t).Pass(t.Context()); err != nil {
		t.Fatalf("first recovery pass after killed worker: %v", err)
	}
	if !nonManaged {
		schedulerAssertEffectHeld(t, f, lease, "in_progress")
		return
	}
	f.assertLifecycle(t, task, "todo", "")
	var count int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND status='pending'", task, lease.Run.RunID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("crash recovery duplicated/lost the accepted run: %d %v", count, err)
	}
	t.Logf("KILLED_WORKER pid=%d signal=SIGKILL wait=confirmed readiness=engine first_pass=ready same_run=true", cmd.Process.Pid)
}
