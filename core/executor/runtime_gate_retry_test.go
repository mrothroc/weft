package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

// --- IsGateTimeout tests ---

func TestIsGateTimeout_DeadlineExceeded(t *testing.T) {
	ctx := context.Background()
	err := context.DeadlineExceeded
	if !IsGateTimeout(ctx, err) {
		t.Error("expected IsGateTimeout to return true for DeadlineExceeded with valid parent ctx")
	}
}

func TestIsGateTimeout_WrappedDeadlineExceeded(t *testing.T) {
	ctx := context.Background()
	err := fmt.Errorf("gate runner: gate %q failed: %w", "code_review", context.DeadlineExceeded)
	if !IsGateTimeout(ctx, err) {
		t.Error("expected IsGateTimeout to return true for wrapped DeadlineExceeded")
	}
}

func TestIsGateTimeout_TimeoutString(t *testing.T) {
	ctx := context.Background()
	err := fmt.Errorf("TIMEOUT: plugin did not respond within 5m")
	if !IsGateTimeout(ctx, err) {
		t.Error("expected IsGateTimeout to return true for error containing TIMEOUT")
	}
}

func TestIsGateTimeout_ParentCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := context.DeadlineExceeded
	if IsGateTimeout(ctx, err) {
		t.Error("expected IsGateTimeout to return false when parent ctx is cancelled")
	}
}

func TestIsGateTimeout_ParentDeadlineExceeded(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-1*time.Second))
	defer cancel()
	err := context.DeadlineExceeded
	if IsGateTimeout(ctx, err) {
		t.Error("expected IsGateTimeout to return false when parent ctx deadline exceeded")
	}
}

func TestIsGateTimeout_NonTimeoutError(t *testing.T) {
	ctx := context.Background()
	err := errors.New("gate service unreachable")
	if IsGateTimeout(ctx, err) {
		t.Error("expected IsGateTimeout to return false for non-timeout error")
	}
}

func TestIsGateTimeout_NilError(t *testing.T) {
	ctx := context.Background()
	if IsGateTimeout(ctx, nil) {
		t.Error("expected IsGateTimeout to return false for nil error")
	}
}

// --- sequenceGateRunner returns errors/results in sequence ---

type sequenceGateRunner struct {
	results []gate.RunResult
	errs    []error
	callIdx int
}

func (s *sequenceGateRunner) RunGates(_ context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
	if s.callIdx >= len(s.errs) {
		return &gate.RunResult{Accepted: true}, nil
	}
	idx := s.callIdx
	s.callIdx++
	if s.errs[idx] != nil {
		return nil, s.errs[idx]
	}
	r := s.results[idx]
	return &r, nil
}

// --- retryGate tests ---

func TestRetryGate_SucceedsOnSecondAttempt(t *testing.T) {
	gr := &sequenceGateRunner{
		errs: []error{
			context.DeadlineExceeded,
			nil,
		},
		results: []gate.RunResult{
			{},
			{Accepted: true, Results: []gate.GateResult{{Passed: true, GateName: "code_review"}}},
		},
	}
	ts := &optionRecordingTaskSource{}
	store := newMockCheckpointStore()
	eng := &stubEngine{output: gate.StageOutput{Data: "output"}}

	lease := TaskLease{
		LeaseToken: "tok-retry",
		TaskID:     "task-retry",
		TaskSpec:   json.RawMessage(`{}`),
		Contract:   TaskContract{RevisionBudget: 3, GateNames: []string{"code_review"}},
	}

	rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, gr, ts)
	rt.SetCheckpointStore(store)
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }

	err := rt.Run(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.completed {
		t.Fatal("expected task to be completed")
	}
	if ts.lastResult == nil || !ts.lastResult.Success {
		t.Fatal("expected successful result")
	}
	if ts.lastResult.RevisionCount != 0 {
		t.Fatalf("expected 0 revisions, got %d", ts.lastResult.RevisionCount)
	}
	if eng.callCount != 1 {
		t.Fatalf("expected 1 engine execution, got %d", eng.callCount)
	}
	if store.saveCount == 0 {
		t.Error("expected checkpoint to be saved before gate retry")
	}
}

func TestRetryGate_BudgetExhausted_Escalates(t *testing.T) {
	gr := &sequenceGateRunner{
		errs: []error{
			context.DeadlineExceeded,
			context.DeadlineExceeded,
			context.DeadlineExceeded,
			context.DeadlineExceeded,
		},
		results: []gate.RunResult{{}, {}, {}, {}},
	}
	ts := &unavailableTaskSource{}
	store := newMockCheckpointStore()
	eng := &stubEngine{output: gate.StageOutput{Data: "output"}}

	lease := TaskLease{
		LeaseToken: "tok-exhaust",
		TaskID:     "task-exhaust",
		TaskSpec:   json.RawMessage(`{}`),
		Contract:   TaskContract{RevisionBudget: 3, GateNames: []string{"code_review"}},
	}

	rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, gr, ts)
	rt.SetCheckpointStore(store)
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }

	err := rt.Run(context.Background())
	if !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	if ts.completed {
		t.Fatal("did not expect task completion after gate retry exhaustion")
	}
	if !ts.escalated {
		t.Fatal("expected escalation after gate retry budget exhaustion")
	}
	if ts.lastEscalation.Reason != "GATE_UNAVAILABLE" {
		t.Fatalf("expected escalation reason %q, got %q", "GATE_UNAVAILABLE", ts.lastEscalation.Reason)
	}
	if eng.callCount != 1 {
		t.Fatalf("expected 1 engine execution, got %d", eng.callCount)
	}
	if store.deleteCount == 0 {
		t.Error("expected checkpoint to be deleted after escalation")
	}
}

func TestRetryGate_CheckpointSavedWithRetryCount(t *testing.T) {
	gr := &sequenceGateRunner{
		errs: []error{
			context.DeadlineExceeded,
			context.DeadlineExceeded,
			nil,
		},
		results: []gate.RunResult{
			{},
			{},
			{Accepted: true, Results: []gate.GateResult{{Passed: true, GateName: "code_review"}}},
		},
	}
	ts := &optionRecordingTaskSource{}
	captureStore := &retryCountCaptureStore{
		inner:       newMockCheckpointStore(),
		retryCounts: make([]int, 0),
	}
	eng := &stubEngine{output: gate.StageOutput{Data: "output"}}

	lease := TaskLease{
		LeaseToken: "tok-count",
		TaskID:     "task-count",
		TaskSpec:   json.RawMessage(`{}`),
		Contract:   TaskContract{RevisionBudget: 3, GateNames: []string{"code_review"}},
	}

	rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, gr, ts)
	rt.SetCheckpointStore(captureStore)
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }

	err := rt.Run(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.completed {
		t.Fatal("expected task to be completed")
	}
	if len(captureStore.retryCounts) < 2 {
		t.Fatalf("expected at least 2 checkpoint saves with retry counts, got %d", len(captureStore.retryCounts))
	}

	foundOne := false
	foundTwo := false
	for _, rc := range captureStore.retryCounts {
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

	// Every retry checkpoint must carry the contract's gate names — the
	// worker resume path rejects empty gate_names as CHECKPOINT_CORRUPTED.
	for i, gn := range captureStore.gateNames {
		if len(gn) != 1 || gn[0] != "code_review" {
			t.Errorf("checkpoint save %d GateNames = %v, want [code_review]", i, gn)
		}
	}
}

func TestRetryGate_SaveTotalIncrementedPerRetryCheckpoint(t *testing.T) {
	beforeSave := GlobalCheckpointMetrics.SaveTotal.Load()

	gr := &sequenceGateRunner{
		errs: []error{
			context.DeadlineExceeded,
			context.DeadlineExceeded,
			nil,
		},
		results: []gate.RunResult{
			{},
			{},
			{Accepted: true, Results: []gate.GateResult{{Passed: true, GateName: "code_review"}}},
		},
	}
	ts := &optionRecordingTaskSource{}
	captureStore := &retryCountCaptureStore{
		inner:       newMockCheckpointStore(),
		retryCounts: make([]int, 0),
	}
	eng := &stubEngine{output: gate.StageOutput{Data: "output"}}

	lease := TaskLease{
		LeaseToken: "tok-retry-metrics",
		TaskID:     "task-retry-metrics",
		TaskSpec:   json.RawMessage(`{}`),
		Contract:   TaskContract{RevisionBudget: 3, GateNames: []string{"code_review"}},
	}

	rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, gr, ts)
	rt.SetCheckpointStore(captureStore)
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }

	if err := rt.Run(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	saveDelta := GlobalCheckpointMetrics.SaveTotal.Load() - beforeSave
	saveCount := captureStore.inner.saveCount
	if saveDelta != int64(saveCount) {
		t.Fatalf("SaveTotal delta = %d, want %d", saveDelta, saveCount)
	}
	if saveCount < 3 {
		t.Fatalf("expected at least 3 successful checkpoint saves, got %d", saveCount)
	}
}

func TestRetryGate_NonTimeoutError_NotRetried(t *testing.T) {
	gr := &sequenceGateRunner{
		errs:    []error{errors.New("plugin crashed")},
		results: []gate.RunResult{{}},
	}
	ts := &unavailableTaskSource{}
	eng := &stubEngine{output: gate.StageOutput{Data: "output"}}

	lease := TaskLease{
		LeaseToken: "tok-nonretry",
		TaskID:     "task-nonretry",
		TaskSpec:   json.RawMessage(`{}`),
		Contract:   TaskContract{RevisionBudget: 3, GateNames: []string{"verification"}},
	}

	rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, gr, ts)
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }

	err := rt.Run(context.Background())
	if !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.failed {
		t.Fatal("expected task failure for non-timeout gate error")
	}
	if ts.failReason != "GATE_ERROR: plugin crashed" {
		t.Fatalf("unexpected fail reason: %s", ts.failReason)
	}
	if gr.callIdx != 1 {
		t.Fatalf("expected 1 gate call, got %d", gr.callIdx)
	}
}

func TestRetryGate_DoesNotConsumeRevisionBudget(t *testing.T) {
	gr := &sequenceGateRunner{
		errs: []error{
			context.DeadlineExceeded,
			nil,
			nil,
		},
		results: []gate.RunResult{
			{},
			{Accepted: false, Violations: []gate.Violation{{Type: "correctness", Description: "wrong"}}},
			{Accepted: true, Results: []gate.GateResult{{Passed: true, GateName: "code_review"}}},
		},
	}
	ts := &optionRecordingTaskSource{}
	eng := &stubEngine{output: gate.StageOutput{Data: "output"}}

	lease := TaskLease{
		LeaseToken: "tok-mixed",
		TaskID:     "task-mixed",
		TaskSpec:   json.RawMessage(`{}`),
		Contract:   TaskContract{RevisionBudget: 2, GateNames: []string{"code_review"}},
	}

	rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, gr, ts)
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }

	err := rt.Run(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.completed {
		t.Fatal("expected task to be completed")
	}
	if ts.lastResult.RevisionCount != 1 {
		t.Fatalf("expected 1 revision, got %d", ts.lastResult.RevisionCount)
	}
	if eng.callCount != 2 {
		t.Fatalf("expected 2 engine executions, got %d", eng.callCount)
	}
}

func TestRetryGate_CancelledDuringBackoffReturnsImmediately(t *testing.T) {
	gr := &sequenceGateRunner{
		errs:    []error{context.DeadlineExceeded},
		results: []gate.RunResult{{}},
	}
	ts := &optionRecordingTaskSource{}
	rt := NewRunnerRuntime(newTestLease(), &stubProvisioner{}, &stubEngine{}, gr, ts)
	rt.gateRetryMax = 1
	rt.gateRetryBaseDelay = 500 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(25*time.Millisecond, cancel)

	start := time.Now()
	_, err := rt.retryGate(ctx, gate.StageOutput{Data: "output"})
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}
	if elapsed >= 250*time.Millisecond {
		t.Fatalf("expected cancellation during backoff, elapsed=%s", elapsed)
	}
}

// --- Test helpers ---

type retryCountCaptureStore struct {
	inner       *mockCheckpointStore
	retryCounts []int
	gateNames   [][]string
}

func (r *retryCountCaptureStore) SaveCheckpoint(ctx context.Context, cp GateCheckpoint) error {
	r.retryCounts = append(r.retryCounts, cp.RetryCount)
	r.gateNames = append(r.gateNames, append([]string(nil), cp.GateNames...))
	return r.inner.SaveCheckpoint(ctx, cp)
}

func (r *retryCountCaptureStore) LoadCheckpoint(ctx context.Context, taskID string) (*GateCheckpoint, error) {
	return r.inner.LoadCheckpoint(ctx, taskID)
}

func (r *retryCountCaptureStore) DeleteCheckpoint(ctx context.Context, taskID string) error {
	return r.inner.DeleteCheckpoint(ctx, taskID)
}

func (r *retryCountCaptureStore) ListCheckpoints(ctx context.Context) ([]GateCheckpoint, error) {
	return r.inner.ListCheckpoints(ctx)
}
