package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// --- executor.IsGateTimeout worker-view tests ---

func TestIsGateTimeout_WorkerViewDeadlineExceeded(t *testing.T) {
	ctx := context.Background()
	err := context.DeadlineExceeded
	if !executor.IsGateTimeout(ctx, err) {
		t.Error("expected true for DeadlineExceeded with valid parent ctx")
	}
}

func TestIsGateTimeout_WorkerViewTimeoutString(t *testing.T) {
	ctx := context.Background()
	err := fmt.Errorf("TIMEOUT: plugin did not respond")
	if !executor.IsGateTimeout(ctx, err) {
		t.Error("expected true for error containing TIMEOUT")
	}
}

func TestIsGateTimeout_WorkerViewParentCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := context.DeadlineExceeded
	if executor.IsGateTimeout(ctx, err) {
		t.Error("expected false when parent ctx is cancelled")
	}
}

func TestIsGateTimeout_WorkerViewNonTimeout(t *testing.T) {
	ctx := context.Background()
	err := fmt.Errorf("plugin crashed")
	if executor.IsGateTimeout(ctx, err) {
		t.Error("expected false for non-timeout error")
	}
}

// --- sequenceGateRunner for workflow tests ---

type wfSequenceGateRunner struct {
	mu      sync.Mutex
	calls   []string
	results []*gate.RunResult
	errs    []error
	callIdx int
}

func (s *wfSequenceGateRunner) RunGates(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, gateNames...)
	if s.callIdx >= len(s.errs) {
		return &gate.RunResult{Accepted: true}, nil
	}
	idx := s.callIdx
	s.callIdx++
	if s.errs[idx] != nil {
		return nil, s.errs[idx]
	}
	return s.results[idx], nil
}

// --- mockCheckpointStore for workflow tests ---

type wfMockCheckpointStore struct {
	mu          sync.Mutex
	checkpoints map[string]*executor.GateCheckpoint
	saveCount   int
	deleteCount int
	retryCounts []int
}

func newWfMockCheckpointStore() *wfMockCheckpointStore {
	return &wfMockCheckpointStore{
		checkpoints: make(map[string]*executor.GateCheckpoint),
	}
}

func (m *wfMockCheckpointStore) SaveCheckpoint(_ context.Context, cp executor.GateCheckpoint) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saveCount++
	m.retryCounts = append(m.retryCounts, cp.RetryCount)
	stored := cp
	m.checkpoints[cp.TaskID] = &stored
	return nil
}

func (m *wfMockCheckpointStore) LoadCheckpoint(_ context.Context, taskID string) (*executor.GateCheckpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp, ok := m.checkpoints[taskID]
	if !ok {
		return nil, fmt.Errorf("not found")
	}
	return cp, nil
}

func (m *wfMockCheckpointStore) ListCheckpoints(_ context.Context) ([]executor.GateCheckpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var result []executor.GateCheckpoint
	for _, cp := range m.checkpoints {
		result = append(result, *cp)
	}
	return result, nil
}

func (m *wfMockCheckpointStore) DeleteCheckpoint(_ context.Context, taskID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleteCount++
	delete(m.checkpoints, taskID)
	return nil
}

// --- Workflow gate retry tests ---

func TestWorkflowGateRetry_SucceedsOnSecondAttempt(t *testing.T) {
	gr := &wfSequenceGateRunner{
		errs: []error{
			context.DeadlineExceeded,
			nil,
		},
		results: []*gate.RunResult{
			nil,
			approveResult("code_review"),
		},
	}
	backend := &wfMockBackend{}
	engine := &wfMockEngine{output: gate.StageOutput{Data: "code"}}
	store := newWfMockCheckpointStore()

	wf := NewWorkflowRunner(backend, func(name string) (executor.RuntimeEngine, error) {
		return engine, nil
	}, &wfMockProvisioner{}, gr)
	wf.SetCheckpointStore(store)
	wf.SetRetryWaitFunc(func(context.Context, time.Duration) error { return nil })

	lease := newTestLease("software-engineering", "in_progress", "completed")
	lease.Contract.GateNames = []string{"code_review"}

	err := wf.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(backend.completeCalls) == 0 {
		t.Fatal("expected task to be completed")
	}

	engine.mu.Lock()
	execCalls := engine.executeCalls
	engine.mu.Unlock()
	// This is the revision-budget proof for gate-timeout retries: the engine
	// was not re-executed, so no revision was consumed while retrying the gate.
	if execCalls != 1 {
		t.Fatalf("expected 1 engine execution, got %d", execCalls)
	}

	backend.mu.Lock()
	progressCalls := append([]wfProgressCall(nil), backend.progressCalls...)
	backend.mu.Unlock()

	foundRetryProgress := false
	for _, pc := range progressCalls {
		if pc.percentage < 0 || pc.percentage > 100 {
			t.Fatalf("workflow gate retry emitted out-of-range progress: percentage=%d", pc.percentage)
		}
		if strings.Contains(pc.message, "Gate verification timeout, retrying") {
			foundRetryProgress = true
			if pc.percentage != 10 {
				t.Fatalf("workflow gate retry progress percentage = %d; want last-known stage percentage 10", pc.percentage)
			}
		}
	}
	if !foundRetryProgress {
		t.Fatal("expected workflow gate retry progress update")
	}

	store.mu.Lock()
	savedCount := store.saveCount
	store.mu.Unlock()
	if savedCount == 0 {
		t.Error("expected checkpoint to be saved before gate retry")
	}
}

func TestWorkflowGateRetry_Escalation(t *testing.T) {
	gr := &wfSequenceGateRunner{
		errs: []error{
			context.DeadlineExceeded,
			context.DeadlineExceeded,
			context.DeadlineExceeded,
			context.DeadlineExceeded,
		},
		results: []*gate.RunResult{nil, nil, nil, nil},
	}
	backend := &auditBackend{}
	engine := &wfMockEngine{output: gate.StageOutput{Data: "code"}}
	store := newWfMockCheckpointStore()

	wf := NewWorkflowRunner(backend, func(name string) (executor.RuntimeEngine, error) {
		return engine, nil
	}, &wfMockProvisioner{}, gr)
	wf.SetCheckpointStore(store)
	wf.SetRetryWaitFunc(func(context.Context, time.Duration) error { return nil })

	lease := newTestLease("software-engineering", "in_progress", "completed")
	lease.Contract.GateNames = []string{"code_review"}

	err := wf.RunWorkflow(context.Background(), &lease)
	if !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(backend.completeCalls) > 0 {
		t.Fatal("did not expect task completion after gate retry exhaustion")
	}

	backend.mu.Lock()
	escalations := backend.escalateCalls
	backend.mu.Unlock()

	foundGateTimeout := false
	for _, esc := range escalations {
		if esc.event.Reason == "GATE_UNAVAILABLE" {
			foundGateTimeout = true
			break
		}
	}
	if !foundGateTimeout {
		t.Fatal("expected escalation with reason GATE_UNAVAILABLE")
	}

	engine.mu.Lock()
	execCalls := engine.executeCalls
	engine.mu.Unlock()
	if execCalls != 1 {
		t.Fatalf("expected 1 engine execution, got %d", execCalls)
	}
}

func TestWorkflowGateRetry_CheckpointPersisted(t *testing.T) {
	gr := &wfSequenceGateRunner{
		errs: []error{
			context.DeadlineExceeded,
			context.DeadlineExceeded,
			nil,
		},
		results: []*gate.RunResult{
			nil,
			nil,
			approveResult("code_review"),
		},
	}
	backend := &wfMockBackend{}
	engine := &wfMockEngine{output: gate.StageOutput{Data: "code"}}
	store := newWfMockCheckpointStore()

	wf := NewWorkflowRunner(backend, func(name string) (executor.RuntimeEngine, error) {
		return engine, nil
	}, &wfMockProvisioner{}, gr)
	wf.SetCheckpointStore(store)
	wf.SetRetryWaitFunc(func(context.Context, time.Duration) error { return nil })

	lease := newTestLease("software-engineering", "in_progress", "completed")
	lease.Contract.GateNames = []string{"code_review"}

	err := wf.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(backend.completeCalls) == 0 {
		t.Fatal("expected task to be completed")
	}

	store.mu.Lock()
	retryCounts := store.retryCounts
	store.mu.Unlock()

	foundOne := false
	foundTwo := false
	for _, rc := range retryCounts {
		if rc == 1 {
			foundOne = true
		}
		if rc == 2 {
			foundTwo = true
		}
	}
	if !foundOne {
		t.Error("expected checkpoint save with RetryCount=1")
	}
	if !foundTwo {
		t.Error("expected checkpoint save with RetryCount=2")
	}
}

func TestWorkflowGateRetry_SaveTotalIncremented(t *testing.T) {
	beforeSave := executor.GlobalCheckpointMetrics.SaveTotal.Load()

	gr := &wfSequenceGateRunner{
		errs: []error{
			context.DeadlineExceeded,
			context.DeadlineExceeded,
			nil,
		},
		results: []*gate.RunResult{
			nil,
			nil,
			approveResult("code_review"),
		},
	}
	backend := &wfMockBackend{}
	engine := &wfMockEngine{output: gate.StageOutput{Data: "code"}}
	store := newWfMockCheckpointStore()

	wf := NewWorkflowRunner(backend, func(name string) (executor.RuntimeEngine, error) {
		return engine, nil
	}, &wfMockProvisioner{}, gr)
	wf.SetCheckpointStore(store)
	wf.SetRetryWaitFunc(func(context.Context, time.Duration) error { return nil })

	lease := newTestLease("software-engineering", "in_progress", "completed")
	lease.Contract.GateNames = []string{"code_review"}

	if err := wf.RunWorkflow(context.Background(), &lease); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	store.mu.Lock()
	saveCount := store.saveCount
	store.mu.Unlock()

	saveDelta := executor.GlobalCheckpointMetrics.SaveTotal.Load() - beforeSave
	if saveDelta != int64(saveCount) {
		t.Fatalf("SaveTotal delta = %d, want %d", saveDelta, saveCount)
	}
	if saveCount < 3 {
		t.Fatalf("expected at least 3 successful checkpoint saves, got %d", saveCount)
	}
}

func TestWorkflowGateRetry_CancelledDuringBackoffReturnsImmediately(t *testing.T) {
	gr := &wfSequenceGateRunner{
		errs:    []error{context.DeadlineExceeded},
		results: []*gate.RunResult{nil},
	}
	backend := &wfMockBackend{}
	engine := &wfMockEngine{output: gate.StageOutput{Data: "code"}}

	wf := NewWorkflowRunner(backend, func(name string) (executor.RuntimeEngine, error) {
		return engine, nil
	}, &wfMockProvisioner{}, gr)
	wf.SetGateRetryConfig(1, 500*time.Millisecond)

	lease := newTestLease("software-engineering", "in_progress", "completed")
	lease.Contract.GateNames = []string{"code_review"}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(25*time.Millisecond, cancel)

	start := time.Now()
	err := wf.RunWorkflow(ctx, &lease)
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}
	if elapsed >= 250*time.Millisecond {
		t.Fatalf("expected cancellation during backoff, elapsed=%s", elapsed)
	}
}

func TestGateTestTimeoutIsNotRetried(t *testing.T) {
	const reason = "Candidate test command timed out after 15m0s — `go test -v ./...`"
	rejection := &gate.RunResult{Reason: reason, Violations: []gate.Violation{{Description: reason}}}
	for _, tc := range []struct {
		name    string
		failure error
	}{
		{"evaluated rejection", nil},
		{"declared backstop", &gate.EvaluationError{Reason: "evaluation_deadline", Err: gate.ErrEvaluationBudgetExhausted}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gr := &wfSequenceGateRunner{errs: []error{tc.failure}, results: []*gate.RunResult{rejection}}
			wf := NewWorkflowRunner(&wfMockBackend{}, nil, &wfMockProvisioner{}, gr)
			store := newWfMockCheckpointStore()
			wf.SetCheckpointStore(store)
			wf.SetRetryWaitFunc(func(context.Context, time.Duration) error { t.Fatal("unexpected gate retry"); return nil })
			lease := newTestLease("workflow", "active", "done")
			got, err := wf.retryWorkflowGate(t.Context(), "active", "check", gate.StageOutput{Data: "work"}, &lease, &executor.Workspace{}, nil, 0, 50, nil)
			if len(gr.calls) != 1 || store.saveCount != 0 {
				t.Fatalf("calls=%v saves=%d", gr.calls, store.saveCount)
			}
			if tc.failure != nil {
				if !errors.Is(err, gate.ErrEvaluationBudgetExhausted) || gate.ClassifyEvaluationError(t.Context(), err) != "evaluation_deadline" {
					t.Fatalf("lost backstop cause: %v", err)
				}
			} else if err != nil || got == nil || got.Accepted || got.Reason != reason || len(got.Violations) != 1 || got.Violations[0].Description != reason {
				t.Fatalf("lost test timeout: %+v %v", got, err)
			}
		})
	}
}
