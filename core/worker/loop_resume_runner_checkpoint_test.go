package worker

// Cross-package regression tests for the RunnerRuntime → WorkerLoop checkpoint
// round trip. RunnerRuntime (core/executor) persists gate checkpoints and
// WorkerLoop.processCheckpoint (this package) validates + resumes them after a
// restart. Before the GateNames fix, RunnerRuntime saved checkpoints WITHOUT
// GateNames, and processCheckpoint rejected every one of them as
// CHECKPOINT_CORRUPTED — executor-path checkpoints could never resume.
//
// These tests exercise the real save paths (gate-pass and gate-retry) end to
// end: save via RunnerRuntime, simulate a worker restart, and prove the
// checkpoint resumes instead of escalating.

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// rrStubProvisioner provisions a fixed, pre-existing directory so the resumed
// checkpoint's WorkspacePath survives the worker restart (os.Stat check).
type rrStubProvisioner struct{ rootDir string }

func (p *rrStubProvisioner) Provision(_ context.Context, _ executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{ID: "ws-rr", RootDir: p.rootDir}, nil
}

func (p *rrStubProvisioner) Cleanup(_ context.Context, _ *executor.Workspace) error { return nil }

// rrStubEngine produces a fixed stage output.
type rrStubEngine struct{}

func (e *rrStubEngine) Execute(_ context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{Data: "rr-exec-output"}, nil
}

// rrCaptureStore wraps resumeMockCheckpointStore and snapshots every save so a
// test can observe the exact checkpoint RunnerRuntime persisted (the runtime
// deletes it again on successful completion). onSave, when set, fires after
// the save is persisted — used to simulate a crash at a precise point.
type rrCaptureStore struct {
	*resumeMockCheckpointStore
	mu        sync.Mutex
	lastSaved *executor.GateCheckpoint
	onSave    func(cp executor.GateCheckpoint)
}

func (c *rrCaptureStore) SaveCheckpoint(ctx context.Context, cp executor.GateCheckpoint) error {
	err := c.resumeMockCheckpointStore.SaveCheckpoint(ctx, cp)
	c.mu.Lock()
	snapshot := cp
	c.lastSaved = &snapshot
	onSave := c.onSave
	c.mu.Unlock()
	if onSave != nil {
		onSave(cp)
	}
	return err
}

func (c *rrCaptureStore) snapshot() *executor.GateCheckpoint {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastSaved == nil {
		return nil
	}
	cp := *c.lastSaved
	return &cp
}

func rrLease(taskID, leaseToken string) executor.TaskLease {
	return executor.TaskLease{Run: fixtureRun(leaseToken, "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute,
		LeaseToken:  leaseToken,
		ExecutionID: taskID + "-execution",
		TaskID:      taskID,
		Contract: executor.TaskContract{
			RevisionBudget: 3,
			GateNames:      []string{"verification", "code_review"},
		},
	}
}

func requireNoCorruptedEscalation(t *testing.T, backend *resumeMockBackend) {
	t.Helper()
	for _, e := range backend.escalateCalls {
		if e.event.Reason == "CHECKPOINT_CORRUPTED" {
			t.Fatalf("RunnerRuntime-written checkpoint was rejected as CHECKPOINT_CORRUPTED on resume")
		}
	}
}

// TestWorkerLoop_ResumeRunnerRuntimeGatePassCheckpoint proves a checkpoint
// written by RunnerRuntime's gate-pass path (saveCheckpoint after gates
// accept) survives WorkerLoop.processCheckpoint validation after a restart
// and resumes to completion instead of escalating CHECKPOINT_CORRUPTED.
func TestWorkerLoop_ResumeRunnerRuntimeGatePassCheckpoint(t *testing.T) {
	tmpDir := t.TempDir()
	store := &rrCaptureStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
	runBackend := &resumeMockBackend{}
	runGateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		res := &gate.RunResult{Accepted: true}
		for _, n := range names {
			res.Results = append(res.Results, gate.GateResult{Passed: true, GateName: n})
		}
		return res, nil
	}}

	lease := rrLease("task-rr-gatepass", "lease-rr-gatepass")
	lease.ExecutionID = "provider-grant:opaque"
	loop := newWorkerLoopForResume(runBackend, runGateRunner, store)
	captured, handle, err := loop.captureExecution(t.Context(), &lease, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer loop.retireExecution(handle)
	if captured.ExecutionID != lease.ExecutionID || handle.Binding().ExecutionID != lease.ExecutionID {
		t.Fatalf("fresh capture changed provider execution ID: %q", captured.ExecutionID)
	}
	rt := executor.NewRunnerRuntime(*captured,
		&rrStubProvisioner{rootDir: tmpDir}, &rrStubEngine{}, runGateRunner, &rrRecordingBackend{resumeMockBackend: runBackend})
	rt.SetCheckpointStore(store)
	if err := rt.Run(context.Background()); err != nil {
		t.Fatalf("RunnerRuntime.Run: %v", err)
	}
	if len(runBackend.completeCalls) != 1 {
		t.Fatalf("expected runtime to complete the task, got %d complete calls", len(runBackend.completeCalls))
	}
	saved := store.snapshot()
	if saved == nil {
		t.Fatal("expected RunnerRuntime to save a gate checkpoint")
	}

	// Simulate a worker restart between the checkpoint save and the deletion
	// on completion: the persisted checkpoint is all the new worker sees.
	restartStore := newResumeMockCheckpointStore()
	if saved.ExecutionID != lease.ExecutionID {
		t.Fatalf("checkpoint execution ID = %q, want %q", saved.ExecutionID, lease.ExecutionID)
	}
	restartStore.add(*saved)
	resumeBackend := &resumeBindingReporter{resumeMockBackend: &resumeMockBackend{}}
	resumeGateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(names[0]), nil
	}}
	wl := newWorkerLoopForResume(resumeBackend, resumeGateRunner, restartStore)

	wrong := *saved
	wrong.ExecutionID = "wrong-provider-execution"
	var admission *RunAdmissionError
	if err := wl.processCheckpoint(t.Context(), &wrong); !errors.As(err, &admission) || len(resumeBackend.completeCalls) != 0 || restartStore.count() != 1 {
		t.Fatalf("mismatched recovery performed effects: %v", err)
	}

	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	if resumeBackend.binding.ExecutionID != lease.ExecutionID || resumeBackend.binding.Lease.Generation != lease.LeaseGeneration {
		t.Fatalf("resumed Complete changed the saved binding: %+v", resumeBackend.binding)
	}
	requireNoCorruptedEscalation(t, resumeBackend.resumeMockBackend)
	if len(resumeBackend.escalateCalls) != 0 {
		t.Fatalf("expected no escalations on resume, got %+v", resumeBackend.escalateCalls)
	}
	if len(resumeBackend.completeCalls) != 1 {
		t.Fatalf("expected resumed checkpoint to complete the task, got %d complete calls", len(resumeBackend.completeCalls))
	}
	if restartStore.count() != 0 {
		t.Error("expected checkpoint to be deleted after successful resume")
	}
}

// TestWorkerLoop_ResumeRunnerRuntimeGateRetryCheckpoint proves a checkpoint
// written by RunnerRuntime's gate-retry path (saveGateRetryCheckpoint before
// each backoff sleep) survives WorkerLoop.processCheckpoint validation after
// a crash mid-retry and resumes to completion instead of escalating
// CHECKPOINT_CORRUPTED.
func TestWorkerLoop_ResumeRunnerRuntimeGateRetryCheckpoint(t *testing.T) {
	tmpDir := t.TempDir()
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := &rrCaptureStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
	// Simulate the worker process dying mid-retry: as soon as the gate-retry
	// checkpoint is persisted, cancel the runtime's context so the backoff
	// wait aborts and Run exits without completing or deleting the checkpoint.
	store.onSave = func(cp executor.GateCheckpoint) {
		if cp.RetryCount >= 1 {
			cancel()
		}
	}
	runBackend := &resumeMockBackend{}
	runGateRunner := &wfMockGateRunner{fn: func(_ context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return nil, context.DeadlineExceeded // gate timeout → retry path
	}}

	rt := executor.NewRunnerRuntime(rrLease("task-rr-gateretry", "lease-rr-gateretry"),
		&rrStubProvisioner{rootDir: tmpDir}, &rrStubEngine{}, runGateRunner, &rrRecordingBackend{resumeMockBackend: runBackend})
	rt.SetCheckpointStore(store)
	if err := rt.Run(runCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected Run to exit with context.Canceled (simulated crash), got %v", err)
	}
	if store.count() != 1 {
		t.Fatalf("expected gate-retry checkpoint to survive the crash, store count = %d", store.count())
	}

	// Restart: same persisted store, fresh worker; gates pass this time.
	resumeBackend := &resumeMockBackend{}
	resumeGateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(names[0]), nil
	}}
	wl := newWorkerLoopForResume(resumeBackend, resumeGateRunner, store)

	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	requireNoCorruptedEscalation(t, resumeBackend)
	if len(resumeBackend.escalateCalls) != 0 {
		t.Fatalf("expected no escalations on resume, got %+v", resumeBackend.escalateCalls)
	}
	if len(resumeBackend.completeCalls) != 1 {
		t.Fatalf("expected resumed checkpoint to complete the task, got %d complete calls", len(resumeBackend.completeCalls))
	}
	// No gate had passed before the crash, so the resume must re-evaluate
	// every gate in the contract.
	got := map[string]bool{}
	resumeGateRunner.mu.Lock()
	for _, c := range resumeGateRunner.calls {
		got[c] = true
	}
	resumeGateRunner.mu.Unlock()
	for _, want := range []string{"verification", "code_review"} {
		if !got[want] {
			t.Errorf("expected resumed evaluation of gate %q, got calls %v", want, resumeGateRunner.calls)
		}
	}
	if store.count() != 0 {
		t.Error("expected checkpoint to be deleted after successful resume")
	}
}

// rrRecordingBackend supplies durable audit acknowledgment for the runtime save path.
type rrRecordingBackend struct {
	*resumeMockBackend
	records []executor.GateEvaluationRecord
}

func (b *rrRecordingBackend) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	b.records = append(b.records, record)
	return nil
}

type resumeBindingReporter struct {
	*resumeMockBackend
	binding executor.LeaseBinding
}

func (r *resumeBindingReporter) Complete(ctx context.Context, token string, result executor.RunResult) error {
	r.binding, _ = executor.LeaseBindingFromContext(ctx)
	return r.resumeMockBackend.Complete(ctx, token, result)
}
