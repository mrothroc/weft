package worker

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/plugin"
)

// timeoutThenPassGateRunner returns a gate timeout error on the first call,
// then succeeds on subsequent calls. Thread-safe for concurrent use.
type timeoutThenPassGateRunner struct {
	mu        sync.Mutex
	callCount int
	onRetry   func(context.Context)
}

func (g *timeoutThenPassGateRunner) RunGates(ctx context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	g.mu.Lock()
	call := g.callCount
	g.callCount++
	g.mu.Unlock()

	if call == 0 {
		return nil, context.DeadlineExceeded
	}
	if g.onRetry != nil {
		g.onRetry(ctx)
	}
	// Build per-gate results for a clean pass.
	var results []gate.GateResult
	for _, n := range names {
		results = append(results, gate.GateResult{Passed: true, GateName: n})
	}
	return &gate.RunResult{Accepted: true, Results: results}, nil
}

// checkpointCapture wraps a mock checkpoint store and records save/delete events
// so the test can inspect them after the run.
type checkpointCapture struct {
	mu          sync.Mutex
	checkpoints map[string]*executor.GateCheckpoint
	saveCount   int
	deleteCount int
}

func newCheckpointCapture() *checkpointCapture {
	return &checkpointCapture{
		checkpoints: make(map[string]*executor.GateCheckpoint),
	}
}

func (c *checkpointCapture) SaveCheckpoint(_ context.Context, cp executor.GateCheckpoint) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.saveCount++
	stored := cp
	c.checkpoints[cp.TaskID] = &stored
	return nil
}

func (c *checkpointCapture) LoadCheckpoint(_ context.Context, taskID string) (*executor.GateCheckpoint, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp, ok := c.checkpoints[taskID]
	if !ok {
		return nil, executor.ErrNoTasks // any error suffices
	}
	return cp, nil
}

func (c *checkpointCapture) DeleteCheckpoint(_ context.Context, taskID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deleteCount++
	delete(c.checkpoints, taskID)
	return nil
}

func (c *checkpointCapture) ListCheckpoints(_ context.Context) ([]executor.GateCheckpoint, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var result []executor.GateCheckpoint
	for _, cp := range c.checkpoints {
		result = append(result, *cp)
	}
	return result, nil
}

func (c *checkpointCapture) getSaveCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.saveCount
}

func (c *checkpointCapture) getDeleteCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deleteCount
}

func (c *checkpointCapture) remaining() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.checkpoints)
}

// TestE2E_CheckpointOnGateTimeout verifies the full checkpoint lifecycle:
// 1. Gate times out on first call -> checkpoint is saved
// 2. Gate succeeds on retry -> task completes
// 3. Checkpoint is deleted after successful completion
// 4. Metrics counters are incremented
func TestE2E_CheckpointOnGateTimeout(t *testing.T) {
	// Reset global metrics for isolated test.
	executor.GlobalCheckpointMetrics.SaveTotal.Store(0)
	executor.GlobalCheckpointMetrics.DeleteTotal.Store(0)
	executor.GlobalCheckpointMetrics.ResumeOK.Store(0)
	executor.GlobalCheckpointMetrics.ResumeFail.Store(0)

	spec, _ := json.Marshal(map[string]string{"title": "checkpoint-timeout-task"})

	backend := &e2eBackend{
		registerResp: coreworker.RegisterResponse{
			WorkerID:          "checkpoint-worker-1",
			Accepted:          true,
			HeartbeatInterval: 100 * time.Millisecond,
		},
		heartbeatResp: coreworker.HeartbeatResponse{OK: true},
		leases: []*executor.TaskLease{
			{Run: fixtureRun("cp-lease-1", "1"), LeaseGeneration: "1",
				LeaseToken:     "cp-lease-1",
				TaskID:         "cp-task-1",
				TaskSpec:       spec,
				RequiredEngine: "test-engine",
				Contract: executor.TaskContract{
					ExecutionTimeout: 30 * time.Second,
					RevisionBudget:   3,
					GateNames:        []string{"code_review"},
				},
			},
		},
		doneCh: make(chan struct{}),
	}

	engineOutput := gate.StageOutput{
		Stage: "execute",
		Data:  "task output for gate evaluation",
	}

	factory := func(engineName string) (executor.RuntimeEngine, error) {
		return &e2eEngine{output: engineOutput}, nil
	}

	gateRunner := &timeoutThenPassGateRunner{}
	cpStore := newCheckpointCapture()
	gateRunner.onRetry = func(ctx context.Context) {
		cp, err := cpStore.LoadCheckpoint(ctx, "cp-task-1")
		if err != nil {
			t.Errorf("checkpoint missing before gate retry: %v", err)
		} else if cp.RetryCount != 1 {
			t.Errorf("checkpoint retry_count = %d, want 1 before gate retry", cp.RetryCount)
		}
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "checkpoint-test-worker",
		Engines:     []string{"test-engine"},
		MaxParallel: 1,
		Version:     "1.0.0",
	}

	loop := newTestWorkerLoop(
		backend, backend, backend, factory,
		trackingTmpdirProvisioner(t), gateRunner,
		identity, 1, 10*time.Millisecond, 50*time.Millisecond,
	)
	loop.SetCheckpointStore(cpStore)
	loop.SetGateRetryConfig(executor.DefaultGateRetryMax, 10*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- loop.Run(ctx)
	}()

	// Wait for task completion or timeout.
	select {
	case <-backend.doneCh:
		// Task completed (either success or failure).
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for task completion")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	// Assertions:

	// 1. Task should complete successfully (gate passed on retry).
	completed := backend.getCompleted()
	if len(completed) != 1 || completed[0] != "cp-lease-1" {
		t.Errorf("completed = %v, want [cp-lease-1]", completed)
	}

	// 2. No failures should be reported.
	failed := backend.getFailed()
	if len(failed) != 0 {
		reasons := backend.getFailedReasons()
		t.Errorf("unexpected failure: tokens=%v reasons=%v", failed, reasons)
	}

	// 3. Checkpoint should have been saved at least once (before gate retry).
	if saves := cpStore.getSaveCount(); saves == 0 {
		t.Error("expected checkpoint to be saved before gate retry, got 0 saves")
	}

	// 4. Checkpoint should have been deleted after successful completion.
	if deletes := cpStore.getDeleteCount(); deletes == 0 {
		t.Error("expected checkpoint to be deleted after success, got 0 deletes")
	}

	// 5. No checkpoints should remain in the store.
	if remaining := cpStore.remaining(); remaining != 0 {
		t.Errorf("expected 0 remaining checkpoints, got %d", remaining)
	}

	// 6. Verify metrics counters were incremented.
	snap := executor.GlobalCheckpointMetrics.Snapshot()
	if snap.SaveTotal == 0 {
		t.Error("expected checkpoint_save_total > 0")
	}
	if snap.DeleteTotal == 0 {
		t.Error("expected checkpoint_delete_total > 0")
	}
}

// TestE2E_CheckpointResumeOnStartup verifies that a worker resumes from a
// checkpoint on startup: a valid checkpoint exists, the gate passes on resume,
// the task completes, and the checkpoint is cleaned up.
func TestE2E_CheckpointResumeOnStartup(t *testing.T) {
	// Reset global metrics for isolated test.
	executor.GlobalCheckpointMetrics.SaveTotal.Store(0)
	executor.GlobalCheckpointMetrics.DeleteTotal.Store(0)
	executor.GlobalCheckpointMetrics.ResumeOK.Store(0)
	executor.GlobalCheckpointMetrics.ResumeFail.Store(0)

	// Create a workspace directory that exists for the checkpoint.
	wsDir := t.TempDir()

	// Pre-populate checkpoint store with a valid checkpoint.
	cpStore := newCheckpointCapture()
	if err := cpStore.SaveCheckpoint(context.Background(), executor.GateCheckpoint{
		TaskID:          "resume-task-1",
		ExecutionID:     "resume-execution",
		LeaseGeneration: "1",
		LeaseToken:      "resume-lease-1",
		WorkspacePath:   wsDir,
		PassedGates: []gate.GateResult{
			{Passed: true, GateName: "verification"},
		},
		StageOutput: json.RawMessage(`{}`),
		RetryCount:  0,
		GateNames:   []string{"verification", "code_review"},
		CreatedAt:   time.Now().Add(-1 * time.Hour),
		ExpiresAt:   time.Now().Add(23 * time.Hour),
	}); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	transport := plugin.NewEmbeddedTransport()
	captured := make(chan map[string]json.RawMessage, 1)
	if err := transport.RegisterHandler("review", "evaluate", func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, err
		}
		captured <- fields
		return json.RawMessage(`{"passed":true,"gate_name":"code_review"}`), nil
	}); err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest([]byte(`
name: resume-fixture
version: "1"
transport: stdio
binary: fixture
components:
  review:
    enabled: true
    handles_gate_types: [code_review]
    config: {review_kind_by_type: {code_review: [change]}}
`))
	if err != nil {
		t.Fatal(err)
	}
	manager := plugin.NewPluginManager()
	t.Cleanup(func() { _ = manager.Close() })
	manager.LoadEmbeddedWithTransport(manifest, transport)
	gateRunner := runcomposition.GateRunner(plugin.NewComponentRouter(manager))

	// Backend: no new leases, just records completions.
	backend := &e2eBackend{savedRun: fixtureRun("resume-lease-1", "1"),
		registerResp: coreworker.RegisterResponse{
			WorkerID:          "resume-worker-1",
			Accepted:          true,
			HeartbeatInterval: 100 * time.Millisecond,
		},
		heartbeatResp: coreworker.HeartbeatResponse{OK: true},
		leases:        nil, // no new leases
		doneCh:        make(chan struct{}),
	}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return &e2eEngine{output: gate.StageOutput{Stage: "execute", Data: "output"}}, nil
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "resume-test-worker",
		Engines:     []string{"test-engine"},
		MaxParallel: 1,
		Version:     "1.0.0",
	}

	loop := newTestWorkerLoop(
		backend, backend, backend, factory,
		trackingTmpdirProvisioner(t), gateRunner,
		identity, 1, 10*time.Millisecond, 50*time.Millisecond,
	)
	loop.SetCheckpointStore(cpStore)

	// Run the loop. The checkpoint resume runs synchronously before polling.
	// After resume, the loop will poll and get ErrNoTasks, then backoff.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- loop.Run(ctx)
	}()

	// Give the loop time to resume and start polling.
	time.Sleep(500 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	// Check the backend recorded a completion for the resumed task.
	completed := backend.getCompleted()
	if len(completed) != 1 || completed[0] != "resume-lease-1" {
		t.Errorf("completed = %v, want [resume-lease-1]", completed)
	}

	select {
	case fields := <-captured:
		if string(fields["gate_name"]) != `"code_review"` || string(fields["review_kind"]) != `"change"` {
			t.Fatalf("checkpoint review frame = %v", fields)
		}
	default:
		t.Fatal("checkpoint recovery sent no review frame")
	}

	// Checkpoint should be cleaned up.
	if remaining := cpStore.remaining(); remaining != 0 {
		t.Errorf("expected 0 remaining checkpoints, got %d", remaining)
	}

	// Metrics: resume_success_total should be incremented.
	snap := executor.GlobalCheckpointMetrics.Snapshot()
	if snap.ResumeOK == 0 {
		t.Error("expected resume_success_total > 0")
	}

}

// TestE2E_CheckpointMetrics_Snapshot verifies the CheckpointMetrics type and
// that atomic counters work correctly.
func TestE2E_CheckpointMetrics_Snapshot(t *testing.T) {
	m := &executor.CheckpointMetrics{}

	m.SaveTotal.Add(3)
	m.DeleteTotal.Add(2)
	m.ResumeOK.Add(1)
	m.ResumeFail.Add(1)

	snap := m.Snapshot()
	if snap.SaveTotal != 3 {
		t.Errorf("SaveTotal = %d, want 3", snap.SaveTotal)
	}
	if snap.DeleteTotal != 2 {
		t.Errorf("DeleteTotal = %d, want 2", snap.DeleteTotal)
	}
	if snap.ResumeOK != 1 {
		t.Errorf("ResumeOK = %d, want 1", snap.ResumeOK)
	}
	if snap.ResumeFail != 1 {
		t.Errorf("ResumeFail = %d, want 1", snap.ResumeFail)
	}
}

// Verify the checkpointCapture satisfies CheckpointStore at compile time.
var _ executor.CheckpointStore = (*checkpointCapture)(nil)
