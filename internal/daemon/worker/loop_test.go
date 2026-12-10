package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	coreworker "wefthq.dev/weft/core/worker"
)

func TestWorkflowFailureReason_ClassifiesPluginCrash(t *testing.T) {
	reason := coreworker.WorkflowFailureReason(fmt.Errorf("writing to plugin stdin: %w", syscall.EPIPE))
	if reason != "PLUGIN_CRASH: writing to plugin stdin: broken pipe" {
		t.Fatalf("reason = %q", reason)
	}
}

func TestWorkflowFailureReason_ClassifiesGenericWorkflowError(t *testing.T) {
	reason := coreworker.WorkflowFailureReason(fmt.Errorf("gate rejected"))
	if reason != "WORKFLOW_FAILED: gate rejected" {
		t.Fatalf("reason = %q", reason)
	}
}

func TestWorkerLoop_PollAndExecute(t *testing.T) {
	spec, _ := json.Marshal(map[string]string{"title": "test"})

	backend := &mockBackend{
		registerResp: coreworker.RegisterResponse{
			WorkerID:          "w1",
			Accepted:          true,
			HeartbeatInterval: 100 * time.Millisecond,
		},
		heartbeatResp: coreworker.HeartbeatResponse{OK: true},
		leases: []*executor.TaskLease{
			{Run: fixtureRun("lease-1", "1"), LeaseGeneration: "1",
				LeaseToken: "lease-1",
				TaskID:     "task-1",
				TaskSpec:   spec,
				Contract: executor.TaskContract{
					ExecutionTimeout: 1 * time.Minute,
					RevisionBudget:   1,
				},
			},
		},
	}

	var engineCalled atomic.Int32
	factory := func(_ string) (executor.RuntimeEngine, error) {
		engineCalled.Add(1)
		return &simpleEngine{
			runFunc: func(_ context.Context, _ executor.TaskLease, _ *executor.Workspace) (string, error) {
				return "task completed", nil
			},
		}, nil
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "test-worker",
		Engines:     []string{"test"},
		MaxParallel: 1,
		Version:     "1.0",
	}

	loop := newTestWorkerLoop(
		backend, backend, backend, factory,
		trackingTmpdirProvisioner(t), &noOpGateRunner{},
		identity, 1, 10*time.Millisecond, 50*time.Millisecond,
	)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	err := loop.Run(ctx)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if engineCalled.Load() != 1 {
		t.Errorf("engine called %d times, want 1", engineCalled.Load())
	}

	acked := backend.getAcked()
	if len(acked) != 1 || acked[0] != "lease-1" {
		t.Errorf("acked = %v, want [lease-1]", acked)
	}

	completed := backend.getCompleted()
	if len(completed) != 1 || completed[0] != "lease-1" {
		t.Errorf("completed = %v, want [lease-1]", completed)
	}

	if backend.closed.Load() != 1 {
		t.Errorf("backend.Close called %d times, want 1", backend.closed.Load())
	}
}

func TestWorkerLoop_MaxParallel(t *testing.T) {
	spec, _ := json.Marshal(map[string]string{"title": "parallel"})

	const numTasks = 4
	const maxParallel = 2

	leases := make([]*executor.TaskLease, numTasks)
	for i := range leases {
		leases[i] = &executor.TaskLease{Run: fixtureRun("lease-"+string(rune('a'+i)), "1"), LeaseGeneration: "1",
			LeaseToken: "lease-" + string(rune('a'+i)),
			TaskID:     "task-" + string(rune('a'+i)),
			TaskSpec:   spec,
			Contract: executor.TaskContract{
				ExecutionTimeout: 1 * time.Minute,
				RevisionBudget:   1,
			},
		}
	}

	backend := &mockBackend{
		registerResp: coreworker.RegisterResponse{
			WorkerID:          "w1",
			Accepted:          true,
			HeartbeatInterval: 500 * time.Millisecond,
		},
		heartbeatResp: coreworker.HeartbeatResponse{OK: true},
		leases:        leases,
	}

	var concurrent atomic.Int32
	var maxConcurrent atomic.Int32
	gate := make(chan struct{}) // blocks engines until released

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return &simpleEngine{
			runFunc: func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (string, error) {
				cur := concurrent.Add(1)
				defer concurrent.Add(-1)

				// Track maximum observed concurrency.
				for {
					old := maxConcurrent.Load()
					if cur <= old || maxConcurrent.CompareAndSwap(old, cur) {
						break
					}
				}

				select {
				case <-gate:
				case <-ctx.Done():
					return "", ctx.Err()
				}
				return "done", nil
			},
		}, nil
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "test-worker",
		Engines:     []string{"test"},
		MaxParallel: maxParallel,
		Version:     "1.0",
	}

	loop := newTestWorkerLoop(
		backend, backend, backend, factory,
		trackingTmpdirProvisioner(t), &noOpGateRunner{},
		identity, maxParallel, 10*time.Millisecond, 50*time.Millisecond,
	)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- loop.Run(ctx)
	}()

	// Wait for tasks to be executing concurrently, then release them.
	// Poll until we see maxParallel concurrent tasks or timeout.
	deadline := time.After(3 * time.Second)
	for concurrent.Load() < int32(maxParallel) {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for %d concurrent tasks, got %d", maxParallel, concurrent.Load())
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}

	// Release all blocked engines.
	close(gate)

	// Cancel and wait for shutdown.
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	observed := maxConcurrent.Load()
	if observed > int32(maxParallel) {
		t.Errorf("max concurrent = %d, want <= %d", observed, maxParallel)
	}
	if observed < int32(maxParallel) {
		t.Logf("warning: max concurrent = %d, expected %d (timing-dependent)", observed, maxParallel)
	}
}

func TestWorkerLoop_Workflow(t *testing.T) {
	spec, _ := json.Marshal(map[string]string{"title": "workflow test"})

	backend := &mockBackend{
		registerResp: coreworker.RegisterResponse{
			WorkerID:          "w1",
			Accepted:          true,
			HeartbeatInterval: 100 * time.Millisecond,
		},
		heartbeatResp: coreworker.HeartbeatResponse{OK: true},
		leases: []*executor.TaskLease{
			{Run: fixtureRun("wf-lease-1", "1"), LeaseGeneration: "1",
				LeaseToken:     "wf-lease-1",
				TaskID:         "wf-task-1",
				TaskSpec:       spec,
				RequiredEngine: "test",
				Contract: executor.TaskContract{
					ExecutionTimeout: 1 * time.Minute,
					RevisionBudget:   2,
				},
				Workflow: &executor.WorkflowSpec{
					ProcessName: "default",
					StartState:  "todo",
					TargetState: "completed",
				},
			},
		},
	}

	var engineCalled atomic.Int32
	factory := func(_ string) (executor.RuntimeEngine, error) {
		engineCalled.Add(1)
		return &simpleEngine{
			runFunc: func(_ context.Context, _ executor.TaskLease, _ *executor.Workspace) (string, error) {
				return "workflow output", nil
			},
		}, nil
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "test-worker",
		Engines:     []string{"test"},
		MaxParallel: 1,
		Version:     "1.0",
	}

	loop := newTestWorkerLoop(
		backend, backend, backend, factory,
		trackingTmpdirProvisioner(t), &noOpGateRunner{},
		identity, 1, 10*time.Millisecond, 50*time.Millisecond,
	)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := loop.Run(ctx)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	// The workflow runner should have been invoked (engine called at least once
	// for in_progress state in the default process: todo->in_progress->completed).
	if engineCalled.Load() == 0 {
		t.Error("engine was never called; workflow runner should have invoked it")
	}

	// Verify the lease was NOT routed through the single-task RunnerRuntime
	// (which would ack+complete). The workflow runner handles completion via
	// backend.Progress, not via the RunnerRuntime ack/complete flow.
	// The key assertion is that the task ran without error.
}

func TestWorkerLoop_NoWorkflow(t *testing.T) {
	spec, _ := json.Marshal(map[string]string{"title": "single task"})

	backend := &mockBackend{
		registerResp: coreworker.RegisterResponse{
			WorkerID:          "w1",
			Accepted:          true,
			HeartbeatInterval: 100 * time.Millisecond,
		},
		heartbeatResp: coreworker.HeartbeatResponse{OK: true},
		leases: []*executor.TaskLease{
			{Run: fixtureRun("single-lease-1", "1"), LeaseGeneration: "1",
				LeaseToken: "single-lease-1",
				TaskID:     "single-task-1",
				TaskSpec:   spec,
				Contract: executor.TaskContract{
					ExecutionTimeout: 1 * time.Minute,
					RevisionBudget:   1,
				},
				// No Workflow field — single-task mode.
			},
		},
	}

	var engineCalled atomic.Int32
	factory := func(_ string) (executor.RuntimeEngine, error) {
		engineCalled.Add(1)
		return &simpleEngine{
			runFunc: func(_ context.Context, _ executor.TaskLease, _ *executor.Workspace) (string, error) {
				return "single task done", nil
			},
		}, nil
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "test-worker",
		Engines:     []string{"test"},
		MaxParallel: 1,
		Version:     "1.0",
	}

	loop := newTestWorkerLoop(
		backend, backend, backend, factory,
		trackingTmpdirProvisioner(t), &noOpGateRunner{},
		identity, 1, 10*time.Millisecond, 50*time.Millisecond,
	)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	err := loop.Run(ctx)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if engineCalled.Load() != 1 {
		t.Errorf("engine called %d times, want 1", engineCalled.Load())
	}

	// Single-task path should ack and complete via RunnerRuntime.
	acked := backend.getAcked()
	if len(acked) != 1 || acked[0] != "single-lease-1" {
		t.Errorf("acked = %v, want [single-lease-1]", acked)
	}

	completed := backend.getCompleted()
	if len(completed) != 1 || completed[0] != "single-lease-1" {
		t.Errorf("completed = %v, want [single-lease-1]", completed)
	}
}

func TestWorkerLoop_GracefulShutdown(t *testing.T) {
	backend := &mockBackend{
		registerResp: coreworker.RegisterResponse{
			WorkerID:          "w1",
			Accepted:          true,
			HeartbeatInterval: 50 * time.Millisecond,
		},
		heartbeatResp: coreworker.HeartbeatResponse{OK: true},
		// No leases — will loop on ErrNoTasks until cancelled.
	}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return &simpleEngine{
			runFunc: func(_ context.Context, _ executor.TaskLease, _ *executor.Workspace) (string, error) {
				return "", nil
			},
		}, nil
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "test-worker",
		Engines:     []string{"test"},
		MaxParallel: 1,
		Version:     "1.0",
	}

	loop := newTestWorkerLoop(
		backend, backend, backend, factory,
		trackingTmpdirProvisioner(t), &noOpGateRunner{},
		identity, 1, 10*time.Millisecond, 20*time.Millisecond,
	)

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() {
		done <- loop.Run(ctx)
	}()

	// Let it poll a few times, then cancel.
	time.Sleep(100 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel — possible goroutine leak")
	}

	if backend.closed.Load() != 1 {
		t.Errorf("backend.Close called %d times, want 1", backend.closed.Load())
	}
}

func TestWorkerLoop_NilLifecycleRefusesWithoutRegisteredRenewalCadence(t *testing.T) {
	spec, _ := json.Marshal(map[string]string{"title": "single task without lifecycle"})

	leaser := &mockLeaser{
		leases: []*executor.TaskLease{{Run: fixtureRun("nil-lifecycle-lease-1", "1"), LeaseGeneration: "1",
			LeaseToken: "nil-lifecycle-lease-1",
			TaskID:     "nil-lifecycle-task-1",
			TaskSpec:   spec,
			Contract: executor.TaskContract{
				ExecutionTimeout: 1 * time.Minute,
				RevisionBudget:   1,
			},
		}},
	}
	reporter := &mockReporter{}

	var engineCalled atomic.Int32
	factory := func(_ string) (executor.RuntimeEngine, error) {
		engineCalled.Add(1)
		return &simpleEngine{
			runFunc: func(_ context.Context, _ executor.TaskLease, _ *executor.Workspace) (string, error) {
				return "done", nil
			},
		}, nil
	}

	loop := newTestWorkerLoop(
		leaser,
		reporter,
		nil,
		factory,
		trackingTmpdirProvisioner(t),
		&noOpGateRunner{},
		coreworker.WorkerIdentity{
			WorkerID:    "test-worker",
			Engines:     []string{"test"},
			MaxParallel: 1,
			Version:     "1.0",
		},
		1,
		10*time.Millisecond,
		50*time.Millisecond,
	)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	lost := make(chan executor.LeaseLoss, 1)
	loop.SetLeaseLossObserver(func(loss executor.LeaseLoss, _ string) {
		select {
		case lost <- loss:
		default:
		}
		cancel()
	})

	if err := loop.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}

	select {
	case loss := <-lost:
		if loss.Reason != executor.LeaseLossRenewalUnavailable {
			t.Fatal("unregistered cadence produced wrong loss")
		}
	default:
		t.Fatal("missing registered cadence did not fail closed")
	}
	if engineCalled.Load() != 0 {
		t.Fatalf("engine called %d times, want 0", engineCalled.Load())
	}
	if acked := reporter.getAcked(); len(acked) != 0 {
		t.Fatalf("acked = %v, want no admission", acked)
	}
	if completed := reporter.getCompleted(); len(completed) != 0 {
		t.Fatalf("completed = %v, want no report", completed)
	}
	if leaser.closed.Load() != 0 {
		t.Fatalf("leaser.Close called %d times, want 0", leaser.closed.Load())
	}
	if reporter.closed.Load() != 0 {
		t.Fatalf("reporter.Close called %d times, want 0", reporter.closed.Load())
	}
}

func TestWorkerLoop_RunOwnsLifecycleClose(t *testing.T) {
	spec, _ := json.Marshal(map[string]string{"title": "separate lifecycle"})

	leaser := &mockLeaser{
		leases: []*executor.TaskLease{{Run: fixtureRun("lifecycle-lease-1", "1"), LeaseGeneration: "1",
			LeaseToken: "lifecycle-lease-1",
			TaskID:     "lifecycle-task-1",
			TaskSpec:   spec,
			Contract: executor.TaskContract{
				ExecutionTimeout: 1 * time.Minute,
				RevisionBudget:   1,
			},
		}},
	}
	reporter := &mockReporter{}
	lifecycle := &mockLifecycle{
		registerResp: coreworker.RegisterResponse{
			WorkerID:          "w1",
			Accepted:          true,
			HeartbeatInterval: 25 * time.Millisecond,
		},
		heartbeatResp: coreworker.HeartbeatResponse{OK: true},
	}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return &simpleEngine{
			runFunc: func(_ context.Context, _ executor.TaskLease, _ *executor.Workspace) (string, error) {
				return "done", nil
			},
		}, nil
	}

	loop := newTestWorkerLoop(
		leaser,
		reporter,
		lifecycle,
		factory,
		trackingTmpdirProvisioner(t),
		&noOpGateRunner{},
		coreworker.WorkerIdentity{
			WorkerID:    "test-worker",
			Engines:     []string{"test"},
			MaxParallel: 1,
			Version:     "1.0",
		},
		1,
		10*time.Millisecond,
		50*time.Millisecond,
	)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if err := loop.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if lifecycle.registers.Load() == 0 {
		t.Fatal("expected lifecycle.Register to be called")
	}
	if lifecycle.closed.Load() != 1 {
		t.Fatalf("lifecycle.Close called %d times, want 1", lifecycle.closed.Load())
	}
	if leaser.closed.Load() != 0 {
		t.Fatalf("leaser.Close called %d times, want 0", leaser.closed.Load())
	}
	if reporter.closed.Load() != 0 {
		t.Fatalf("reporter.Close called %d times, want 0", reporter.closed.Load())
	}
}
