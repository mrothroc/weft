package executor

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

// mockCheckpointStore is an in-memory CheckpointStore for testing.
type mockCheckpointStore struct {
	mu          sync.Mutex
	checkpoints map[string]*GateCheckpoint
	saveCount   int
	deleteCount int
	saveErr     error
	deleteErr   error
}

func newMockCheckpointStore() *mockCheckpointStore {
	return &mockCheckpointStore{
		checkpoints: make(map[string]*GateCheckpoint),
	}
}

func (m *mockCheckpointStore) SaveCheckpoint(_ context.Context, cp GateCheckpoint) error {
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

func (m *mockCheckpointStore) LoadCheckpoint(_ context.Context, taskID string) (*GateCheckpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp, ok := m.checkpoints[taskID]
	if !ok {
		return nil, fmt.Errorf("not found")
	}
	return cp, nil
}

func (m *mockCheckpointStore) ListCheckpoints(_ context.Context) ([]GateCheckpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var result []GateCheckpoint
	for _, cp := range m.checkpoints {
		result = append(result, *cp)
	}
	return result, nil
}

func (m *mockCheckpointStore) DeleteCheckpoint(_ context.Context, taskID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleteCount++
	if m.deleteErr != nil {
		return m.deleteErr
	}
	delete(m.checkpoints, taskID)
	return nil
}

func (m *mockCheckpointStore) get(taskID string) *GateCheckpoint {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.checkpoints[taskID]
}

func TestCheckpoint_SavedAfterGatePass(t *testing.T) {
	store := newMockCheckpointStore()
	ts := &optionRecordingTaskSource{}
	engine := &stubEngine{output: gate.StageOutput{Data: "test-output"}}
	gr := &stubGateRunner{results: []gate.RunResult{
		{Accepted: true, Results: []gate.GateResult{{Passed: true, GateName: "verification"}}},
	}}
	prov := &stubProvisioner{}

	lease := TaskLease{
		LeaseToken: "tok-1",
		TaskID:     "task-1",
		Contract:   TaskContract{RevisionBudget: 3, GateNames: []string{"verification"}},
	}

	rt := NewRunnerRuntime(lease, prov, engine, gr, ts)
	rt.SetCheckpointStore(store)

	err := rt.Run(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Verify checkpoint was saved (saveCount > 0) and then deleted on completion.
	if store.saveCount == 0 {
		t.Error("expected checkpoint to be saved after gate pass")
	}

	// After successful completion, checkpoint should be deleted.
	if store.deleteCount == 0 {
		t.Error("expected checkpoint to be deleted after completion")
	}
	if cp := store.get("task-1"); cp != nil {
		t.Error("expected checkpoint to be removed from store after completion")
	}
}

func TestCheckpoint_SaveTotalIncremented(t *testing.T) {
	beforeSave := GlobalCheckpointMetrics.SaveTotal.Load()
	beforeDelete := GlobalCheckpointMetrics.DeleteTotal.Load()

	store := newMockCheckpointStore()
	ts := &optionRecordingTaskSource{}
	engine := &stubEngine{output: gate.StageOutput{Data: "test-output"}}
	gr := &stubGateRunner{results: []gate.RunResult{
		{Accepted: true, Results: []gate.GateResult{{Passed: true, GateName: "verification"}}},
	}}
	prov := &stubProvisioner{}

	lease := TaskLease{
		LeaseToken: "tok-metrics",
		TaskID:     "task-metrics",
		Contract:   TaskContract{RevisionBudget: 3, GateNames: []string{"verification"}},
	}

	rt := NewRunnerRuntime(lease, prov, engine, gr, ts)
	rt.SetCheckpointStore(store)

	if err := rt.Run(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	saveDelta := GlobalCheckpointMetrics.SaveTotal.Load() - beforeSave
	deleteDelta := GlobalCheckpointMetrics.DeleteTotal.Load() - beforeDelete
	if saveDelta != int64(store.saveCount) {
		t.Fatalf("SaveTotal delta = %d, want %d", saveDelta, store.saveCount)
	}
	if deleteDelta != int64(store.deleteCount) {
		t.Fatalf("DeleteTotal delta = %d, want %d", deleteDelta, store.deleteCount)
	}
	if saveDelta < 1 {
		t.Fatalf("expected SaveTotal delta >= 1, got %d", saveDelta)
	}
	if deleteDelta < 1 {
		t.Fatalf("expected DeleteTotal delta >= 1, got %d", deleteDelta)
	}
}

func TestCheckpoint_CorrectFields(t *testing.T) {
	// Use a checkpoint store that captures the saved checkpoint before deletion.
	store := &captureCheckpointStore{
		inner: newMockCheckpointStore(),
	}
	ts := &optionRecordingTaskSource{}
	engine := &stubEngine{output: gate.StageOutput{Data: "output-data"}}
	gr := &stubGateRunner{results: []gate.RunResult{
		{Accepted: true, Results: []gate.GateResult{
			{Passed: true, GateName: "verification"},
		}},
	}}
	prov := &stubProvisioner{}

	lease := TaskLease{
		LeaseToken:     "tok-fields",
		TaskID:         "task-fields",
		RequiredEngine: "codex",
		Contract:       TaskContract{RevisionBudget: 3, Model: "gpt-5", GateNames: []string{"verification"}},
	}

	rt := NewRunnerRuntime(lease, prov, engine, gr, ts)
	rt.SetCheckpointStore(store)

	if err := rt.Run(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	cp := store.lastSaved
	if cp == nil {
		t.Fatal("expected checkpoint to be captured")
	}
	if cp.TaskID != "task-fields" {
		t.Errorf("TaskID = %q, want %q", cp.TaskID, "task-fields")
	}
	if cp.LeaseToken != "tok-fields" {
		t.Errorf("LeaseToken = %q, want %q", cp.LeaseToken, "tok-fields")
	}
	if cp.WorkspacePath != "/tmp/workspace" {
		t.Errorf("WorkspacePath = %q, want %q", cp.WorkspacePath, "/tmp/workspace")
	}
	// The checkpoint records the engine and model of the run it
	// resumes, because a worker that only has a checkpoint (no TaskLease) must
	// still tell a redispatch which engine and model to resume on.
	if cp.RequiredEngine != "codex" {
		t.Errorf("RequiredEngine = %q, want %q", cp.RequiredEngine, "codex")
	}
	if cp.Model != "gpt-5" {
		t.Errorf("Model = %q, want %q", cp.Model, "gpt-5")
	}
	if len(cp.PassedGates) != 1 {
		t.Errorf("PassedGates length = %d, want 1", len(cp.PassedGates))
	}
	if cp.StageOutput == nil {
		t.Error("expected StageOutput to be non-nil")
	}
	// GateNames must mirror the task contract — the worker resume path
	// rejects checkpoints with empty gate_names as CHECKPOINT_CORRUPTED.
	if len(cp.GateNames) != 1 || cp.GateNames[0] != "verification" {
		t.Errorf("GateNames = %v, want [verification]", cp.GateNames)
	}
}

// captureCheckpointStore wraps a mockCheckpointStore and captures the last
// saved checkpoint before it gets deleted.
type captureCheckpointStore struct {
	inner     *mockCheckpointStore
	lastSaved *GateCheckpoint
}

func (c *captureCheckpointStore) SaveCheckpoint(ctx context.Context, cp GateCheckpoint) error {
	stored := cp
	c.lastSaved = &stored
	return c.inner.SaveCheckpoint(ctx, cp)
}

func (c *captureCheckpointStore) LoadCheckpoint(ctx context.Context, taskID string) (*GateCheckpoint, error) {
	return c.inner.LoadCheckpoint(ctx, taskID)
}

func (c *captureCheckpointStore) DeleteCheckpoint(ctx context.Context, taskID string) error {
	return c.inner.DeleteCheckpoint(ctx, taskID)
}

func (c *captureCheckpointStore) ListCheckpoints(ctx context.Context) ([]GateCheckpoint, error) {
	return c.inner.ListCheckpoints(ctx)
}

func TestCheckpoint_DeletedAfterBudgetExhausted(t *testing.T) {
	store := newMockCheckpointStore()
	ts := &optionRecordingTaskSource{}
	engine := &stubEngine{output: gate.StageOutput{Data: "test-output"}}
	// Gate always rejects.
	gr := &stubGateRunner{results: []gate.RunResult{
		{Accepted: false, Violations: []gate.Violation{{Description: "fail"}}, GateFamilyName: "ver"},
		{Accepted: false, Violations: []gate.Violation{{Description: "fail"}}, GateFamilyName: "ver"},
	}}
	prov := &stubProvisioner{}

	lease := TaskLease{
		LeaseToken: "tok-budget",
		TaskID:     "task-budget",
		Contract:   TaskContract{RevisionBudget: 1, GateNames: []string{"verification"}},
	}

	rt := NewRunnerRuntime(lease, prov, engine, gr, ts)
	rt.SetCheckpointStore(store)

	if err := rt.Run(context.Background()); !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	if ts.failed || !ts.escalated {
		t.Error("expected budget escalation without Fail")
	}
	// Checkpoint should be deleted on failure.
	if store.deleteCount == 0 {
		t.Error("expected checkpoint to be deleted after budget exhaustion")
	}
	if cp := store.get("task-budget"); cp != nil {
		t.Error("expected checkpoint to be removed from store")
	}
}

func TestCheckpoint_NilStoreNoPanic(t *testing.T) {
	ts := &optionRecordingTaskSource{}
	engine := &stubEngine{output: gate.StageOutput{Data: "test-output"}}
	gr := &stubGateRunner{results: []gate.RunResult{
		{Accepted: true, Results: []gate.GateResult{{Passed: true, GateName: "verification"}}},
	}}
	prov := &stubProvisioner{}

	lease := TaskLease{
		LeaseToken: "tok-nil",
		TaskID:     "task-nil",
		Contract:   TaskContract{RevisionBudget: 3, GateNames: []string{"verification"}},
	}

	rt := NewRunnerRuntime(lease, prov, engine, gr, ts)
	// Do NOT call SetCheckpointStore — verify no panic.

	if err := rt.Run(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.completed {
		t.Error("expected task to complete successfully with nil checkpoint store")
	}
}

func TestCheckpoint_SaveErrorDoesNotFailTask(t *testing.T) {
	store := newMockCheckpointStore()
	store.saveErr = fmt.Errorf("disk full")
	ts := &optionRecordingTaskSource{}
	engine := &stubEngine{output: gate.StageOutput{Data: "test-output"}}
	gr := &stubGateRunner{results: []gate.RunResult{
		{Accepted: true, Results: []gate.GateResult{{Passed: true, GateName: "verification"}}},
	}}
	prov := &stubProvisioner{}

	lease := TaskLease{
		LeaseToken: "tok-save-err",
		TaskID:     "task-save-err",
		Contract:   TaskContract{RevisionBudget: 3, GateNames: []string{"verification"}},
	}

	rt := NewRunnerRuntime(lease, prov, engine, gr, ts)
	rt.SetCheckpointStore(store)

	if err := rt.Run(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Task should still complete despite save error.
	if !ts.completed {
		t.Error("expected task to complete despite checkpoint save error")
	}
}

func TestCheckpoint_SaveErrorDoesNotIncrementSaveTotal(t *testing.T) {
	beforeSave := GlobalCheckpointMetrics.SaveTotal.Load()

	store := newMockCheckpointStore()
	store.saveErr = fmt.Errorf("disk full")
	ts := &optionRecordingTaskSource{}
	engine := &stubEngine{output: gate.StageOutput{Data: "test-output"}}
	gr := &stubGateRunner{results: []gate.RunResult{
		{Accepted: true, Results: []gate.GateResult{{Passed: true, GateName: "verification"}}},
	}}
	prov := &stubProvisioner{}

	lease := TaskLease{
		LeaseToken: "tok-save-err-metrics",
		TaskID:     "task-save-err-metrics",
		Contract:   TaskContract{RevisionBudget: 3, GateNames: []string{"verification"}},
	}

	rt := NewRunnerRuntime(lease, prov, engine, gr, ts)
	rt.SetCheckpointStore(store)

	if err := rt.Run(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	saveDelta := GlobalCheckpointMetrics.SaveTotal.Load() - beforeSave
	if saveDelta != 0 {
		t.Fatalf("SaveTotal delta = %d, want 0", saveDelta)
	}
	if store.saveCount < 1 {
		t.Fatalf("expected store SaveCheckpoint to be attempted, got %d", store.saveCount)
	}
}

func TestCheckpoint_DeleteErrorDoesNotFailTask(t *testing.T) {
	store := newMockCheckpointStore()
	store.deleteErr = fmt.Errorf("io error")
	ts := &optionRecordingTaskSource{}
	engine := &stubEngine{output: gate.StageOutput{Data: "test-output"}}
	gr := &stubGateRunner{results: []gate.RunResult{
		{Accepted: true, Results: []gate.GateResult{{Passed: true, GateName: "verification"}}},
	}}
	prov := &stubProvisioner{}

	lease := TaskLease{
		LeaseToken: "tok-del-err",
		TaskID:     "task-del-err",
		Contract:   TaskContract{RevisionBudget: 3, GateNames: []string{"verification"}},
	}

	rt := NewRunnerRuntime(lease, prov, engine, gr, ts)
	rt.SetCheckpointStore(store)
	// Suppress unused time import — used by GateCheckpoint internally.
	_ = time.Now()

	if err := rt.Run(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.completed {
		t.Error("expected task to complete despite checkpoint delete error")
	}
}
