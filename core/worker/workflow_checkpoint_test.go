package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// cpMockCheckpointStore is an in-memory CheckpointStore for testing.
type cpMockCheckpointStore struct {
	mu          sync.Mutex
	checkpoints map[string]*executor.GateCheckpoint
	saveCount   int
	deleteCount int
	saveErr     error
	deleteErr   error
}

func newCPMockCheckpointStore() *cpMockCheckpointStore {
	return &cpMockCheckpointStore{
		checkpoints: make(map[string]*executor.GateCheckpoint),
	}
}

func (m *cpMockCheckpointStore) SaveCheckpoint(_ context.Context, cp executor.GateCheckpoint) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saveCount++
	if m.saveErr != nil {
		return m.saveErr
	}
	stored := cp
	m.checkpoints[cp.TaskID] = &stored
	return nil
}

func (m *cpMockCheckpointStore) LoadCheckpoint(_ context.Context, taskID string) (*executor.GateCheckpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp, ok := m.checkpoints[taskID]
	if !ok {
		return nil, fmt.Errorf("not found")
	}
	return cp, nil
}

func (m *cpMockCheckpointStore) ListCheckpoints(_ context.Context) ([]executor.GateCheckpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var result []executor.GateCheckpoint
	for _, cp := range m.checkpoints {
		result = append(result, *cp)
	}
	return result, nil
}

func (m *cpMockCheckpointStore) DeleteCheckpoint(_ context.Context, taskID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleteCount++
	if m.deleteErr != nil {
		return m.deleteErr
	}
	delete(m.checkpoints, taskID)
	return nil
}

func (m *cpMockCheckpointStore) get(taskID string) *executor.GateCheckpoint {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.checkpoints[taskID]
}

// TestWorkflow_CheckpointAfterGatePass verifies that a checkpoint is saved
// after each gate passes in the workflow's gate evaluation loop.
// Uses the software-engineering process which has verification +
// acceptance_check + code_review gates on in_progress -> verified.
func TestWorkflow_CheckpointAfterGatePass(t *testing.T) {
	store := newCPMockCheckpointStore()
	backend := &wfMockBackend{}
	engine := &wfMockEngine{output: gate.StageOutput{Data: "test-output"}}
	prov := &wfMockProvisioner{}

	// Gate runner that approves all gates.
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(names[0]), nil
	}}

	factory := func(name string) (executor.RuntimeEngine, error) {
		return engine, nil
	}

	// software-engineering: in_progress -> verified has gates
	// (verification, acceptance_check, code_review).
	// verified -> reviewing -> completed
	lease := newTestLease("software-engineering", "in_progress", "completed")

	wf := NewWorkflowRunner(backend, factory, prov, gateRunner)
	wf.SetCheckpointStore(store)

	err := wf.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Checkpoint should have been saved after gates passed.
	// The in_progress -> verified transition has 3 gates
	// (verification, acceptance_check, code_review). Each passing gate
	// triggers a saveCheckpoint call.
	if store.saveCount == 0 {
		t.Error("expected checkpoint to be saved after gate pass")
	}
	if store.saveCount < 2 {
		t.Errorf("expected at least 2 saves (one per passing gate), got %d", store.saveCount)
	}

	// After successful completion, checkpoint should be deleted.
	if store.deleteCount == 0 {
		t.Error("expected checkpoint to be deleted after workflow completion")
	}
	if cp := store.get(lease.TaskID); cp != nil {
		t.Error("expected checkpoint to be removed from store after completion")
	}
}

// TestWorkflow_CheckpointDeletedAfterBudgetExhausted verifies that the checkpoint
// is deleted when the gate revision budget is exhausted.
func TestWorkflow_CheckpointDeletedAfterBudgetExhausted(t *testing.T) {
	store := newCPMockCheckpointStore()
	backend := &wfMockBackend{}
	engine := &wfMockEngine{output: gate.StageOutput{Data: "test-output"}}
	prov := &wfMockProvisioner{}

	// Gate always rejects.
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return rejectResult(names[0], "always fails"), nil
	}}

	factory := func(name string) (executor.RuntimeEngine, error) {
		return engine, nil
	}

	// software-engineering: in_progress -> verified has gates that will reject.
	lease := newTestLease("software-engineering", "in_progress", "completed")
	lease.Contract.RevisionBudget = 1

	wf := NewWorkflowRunner(backend, factory, prov, gateRunner)
	wf.SetCheckpointStore(store)

	err := wf.RunWorkflow(context.Background(), &lease)
	if !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	// Budget exhaustion should escalate without failing the task.
	if len(backend.failCalls) != 0 {
		t.Errorf("expected no fail calls due to budget exhaustion escalation, got %d", len(backend.failCalls))
	}
	if len(backend.escalateCalls) == 0 {
		t.Error("expected task to be escalated due to budget exhaustion")
	}

	// Checkpoint should be deleted on budget exhaustion.
	if store.deleteCount == 0 {
		t.Error("expected checkpoint to be deleted after budget exhaustion")
	}
	if cp := store.get(lease.TaskID); cp != nil {
		t.Error("expected checkpoint to be removed from store")
	}
}

func TestWorkflow_CheckpointDeleteTotalIncremented(t *testing.T) {
	beforeDelete := executor.GlobalCheckpointMetrics.DeleteTotal.Load()

	store := newCPMockCheckpointStore()
	backend := &wfMockBackend{}
	engine := &wfMockEngine{output: gate.StageOutput{Data: "test-output"}}
	prov := &wfMockProvisioner{}

	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return rejectResult(names[0], "always fails"), nil
	}}

	factory := func(name string) (executor.RuntimeEngine, error) {
		return engine, nil
	}

	lease := newTestLease("software-engineering", "in_progress", "completed")
	lease.Contract.RevisionBudget = 1

	wf := NewWorkflowRunner(backend, factory, prov, gateRunner)
	wf.SetCheckpointStore(store)

	if err := wf.RunWorkflow(context.Background(), &lease); !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	deleteDelta := executor.GlobalCheckpointMetrics.DeleteTotal.Load() - beforeDelete
	if deleteDelta != int64(store.deleteCount) {
		t.Fatalf("DeleteTotal delta = %d, want %d", deleteDelta, store.deleteCount)
	}
	if deleteDelta < 1 {
		t.Fatalf("expected DeleteTotal delta >= 1, got %d", deleteDelta)
	}
}

// TestWorkflow_NilCheckpointStoreNoPanic verifies backward compatibility
// when no CheckpointStore is set.
func TestWorkflow_NilCheckpointStoreNoPanic(t *testing.T) {
	backend := &wfMockBackend{}
	engine := &wfMockEngine{output: gate.StageOutput{Data: "test-output"}}
	prov := &wfMockProvisioner{}

	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(names[0]), nil
	}}

	factory := func(name string) (executor.RuntimeEngine, error) {
		return engine, nil
	}

	lease := newTestLease("software-engineering", "in_progress", "completed")

	// Do NOT call SetCheckpointStore — verify no panic.
	wf := NewWorkflowRunner(backend, factory, prov, gateRunner)

	err := wf.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(backend.completeCalls) == 0 {
		t.Error("expected workflow to complete successfully with nil checkpoint store")
	}
}

// TestWorkflow_CheckpointFieldsCorrect verifies that saved checkpoints contain
// the correct task_id, lease_token, workspace path, and passed gates.
func TestWorkflow_CheckpointFieldsCorrect(t *testing.T) {
	// Use a store that captures the last saved checkpoint.
	innerStore := newCPMockCheckpointStore()
	store := &cpCaptureStore{inner: innerStore}
	backend := &wfMockBackend{}
	engine := &wfMockEngine{output: gate.StageOutput{Data: "test-output"}}
	prov := &wfMockProvisioner{}

	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(names[0]), nil
	}}

	factory := func(name string) (executor.RuntimeEngine, error) {
		return engine, nil
	}

	lease := newTestLease("software-engineering", "in_progress", "completed")
	lease.Contract.Model = "gpt-5"

	wf := NewWorkflowRunner(backend, factory, prov, gateRunner)
	wf.SetCheckpointStore(store)

	err := wf.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	cp := store.lastSaved
	if cp == nil {
		t.Fatal("expected checkpoint to be captured")
	}
	if cp.TaskID != lease.TaskID {
		t.Errorf("TaskID = %q, want %q", cp.TaskID, lease.TaskID)
	}
	if cp.LeaseToken != lease.LeaseToken {
		t.Errorf("LeaseToken = %q, want %q", cp.LeaseToken, lease.LeaseToken)
	}
	if cp.WorkspacePath != "/tmp/test-ws" {
		t.Errorf("WorkspacePath = %q, want %q", cp.WorkspacePath, "/tmp/test-ws")
	}
	// The workflow save site records the lease's engine and model, so
	// a checkpoint-only resume escalation can name the engine for redispatch.
	if cp.RequiredEngine != lease.RequiredEngine {
		t.Errorf("RequiredEngine = %q, want %q", cp.RequiredEngine, lease.RequiredEngine)
	}
	if cp.Model != lease.Contract.Model {
		t.Errorf("Model = %q, want %q", cp.Model, lease.Contract.Model)
	}
	if len(cp.PassedGates) == 0 {
		t.Error("expected PassedGates to be non-empty")
	}
}

// cpCaptureStore wraps a store and captures the last saved checkpoint.
type cpCaptureStore struct {
	inner     *cpMockCheckpointStore
	lastSaved *executor.GateCheckpoint
}

func (c *cpCaptureStore) SaveCheckpoint(ctx context.Context, cp executor.GateCheckpoint) error {
	stored := cp
	c.lastSaved = &stored
	return c.inner.SaveCheckpoint(ctx, cp)
}

func (c *cpCaptureStore) LoadCheckpoint(ctx context.Context, taskID string) (*executor.GateCheckpoint, error) {
	return c.inner.LoadCheckpoint(ctx, taskID)
}

func (c *cpCaptureStore) DeleteCheckpoint(ctx context.Context, taskID string) error {
	return c.inner.DeleteCheckpoint(ctx, taskID)
}

func (c *cpCaptureStore) ListCheckpoints(ctx context.Context) ([]executor.GateCheckpoint, error) {
	return c.inner.ListCheckpoints(ctx)
}

var errCheckpointDehydrateTest = errors.New("dehydrate failed (test)")

// stubWorkspaceDehydrator is a test WorkspaceDehydrator returning a fixed URI
// (or error) and recording its calls.
type stubWorkspaceDehydrator struct {
	uri   string
	err   error
	calls int
}

func (s *stubWorkspaceDehydrator) Dehydrate(_ context.Context, _ string, _ string) (string, error) {
	s.calls++
	return s.uri, s.err
}

// TestWorkflow_CheckpointDehydratesAndPersistsURI verifies that when a
// WorkspaceDehydrator is configured, saveWorkflowCheckpoint dehydrates the
// workspace and records the returned URI on the checkpoint.
func TestWorkflow_CheckpointDehydratesAndPersistsURI(t *testing.T) {
	innerStore := newCPMockCheckpointStore()
	store := &cpCaptureStore{inner: innerStore}
	backend := &wfMockBackend{}
	engine := &wfMockEngine{output: gate.StageOutput{Data: "test-output"}}
	prov := &wfMockProvisioner{}

	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(names[0]), nil
	}}
	factory := func(name string) (executor.RuntimeEngine, error) { return engine, nil }

	lease := newTestLease("software-engineering", "in_progress", "completed")

	wf := NewWorkflowRunner(backend, factory, prov, gateRunner)
	wf.SetCheckpointStore(store)
	dehydrator := &stubWorkspaceDehydrator{uri: "gs://bucket/task/workspace.tar.gz"}
	wf.SetWorkspaceDehydrator(dehydrator)

	if err := wf.RunWorkflow(context.Background(), &lease); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if dehydrator.calls == 0 {
		t.Error("expected workspace dehydrator to be invoked during checkpoint save")
	}
	cp := store.lastSaved
	if cp == nil {
		t.Fatal("expected a checkpoint to be captured")
	}
	if cp.WorkspaceURI != "gs://bucket/task/workspace.tar.gz" {
		t.Errorf("WorkspaceURI = %q, want the dehydrated URI", cp.WorkspaceURI)
	}
}

// TestWorkflow_CheckpointDehydrationFailureIsBestEffort verifies that a
// dehydration error does not fail the checkpoint; the checkpoint is still saved
// with an empty WorkspaceURI.
func TestWorkflow_CheckpointDehydrationFailureIsBestEffort(t *testing.T) {
	innerStore := newCPMockCheckpointStore()
	store := &cpCaptureStore{inner: innerStore}
	backend := &wfMockBackend{}
	engine := &wfMockEngine{output: gate.StageOutput{Data: "test-output"}}
	prov := &wfMockProvisioner{}

	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(names[0]), nil
	}}
	factory := func(name string) (executor.RuntimeEngine, error) { return engine, nil }

	lease := newTestLease("software-engineering", "in_progress", "completed")

	wf := NewWorkflowRunner(backend, factory, prov, gateRunner)
	wf.SetCheckpointStore(store)
	wf.SetWorkspaceDehydrator(&stubWorkspaceDehydrator{err: errCheckpointDehydrateTest})

	if err := wf.RunWorkflow(context.Background(), &lease); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	cp := store.lastSaved
	if cp == nil {
		t.Fatal("expected a checkpoint to be captured despite dehydration failure")
	}
	if cp.WorkspaceURI != "" {
		t.Errorf("WorkspaceURI = %q, want empty after dehydration failure", cp.WorkspaceURI)
	}
}

// TestWorkerLoop_PropagatesCheckpointStore verifies that SetCheckpointStore
// on WorkerLoop propagates to both the WorkerLoop's own field and the
// WorkflowRunner.
func TestWorkerLoop_PropagatesCheckpointStore(t *testing.T) {
	store := newCPMockCheckpointStore()

	// Create a WorkerLoop with minimal dependencies (nils are ok since we
	// only test the setter propagation, not actual task execution).
	wl := newTestWorkerLoop(nil, nil, nil, nil, nil, nil, WorkerIdentity{}, 1, 0, 0)
	wl.SetCheckpointStore(store)

	// Verify the checkpoint store was propagated to the WorkflowRunner.
	if wl.workflowRunner.checkpointStore == nil {
		t.Error("expected checkpoint store to be propagated to WorkflowRunner")
	}
	if wl.checkpointStore == nil {
		t.Error("expected checkpoint store to be set on WorkerLoop")
	}
}
