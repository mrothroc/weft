package worker

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// The adopting caller owns the permit through the handle, so an admission
// refusal must not release it here.
func TestReviewAdoptRefusalLeavesPermitWithHandleOwner(t *testing.T) {
	releases := 0
	binding := executor.LeaseBinding{Run: fixtureRun("tok", "1"), ExecutionID: "exec", TaskID: "task", Lease: executor.LeaseRef{Token: "tok", Generation: "1"}}
	h := newLeaseHandle(t.Context(), binding, func() { releases++ }, nil)
	lease := executor.TaskLease{Run: binding.Run, LeaseToken: "tok", LeaseGeneration: "1", TaskID: "other"}
	_, _, err := captureRunExecution(t.Context(), &lease, nil, h, false, func(context.Context, executor.LeaseLoss) {})
	var refusal *RunAdmissionError
	if !errors.As(err, &refusal) {
		t.Fatalf("adopted binding mismatch not refused: %v", err)
	}
	if releases != 0 {
		t.Fatalf("adoption refusal released the caller-owned permit: %d", releases)
	}
	h.Retire()
	if releases != 1 {
		t.Fatalf("handle owner did not release exactly once: %d", releases)
	}
	h.Retire()
	if releases != 1 {
		t.Fatalf("repeat retire double-released the permit: %d", releases)
	}
}

type reviewRecordingSink struct{}

func (reviewRecordingSink) Deliver(_ context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	return executor.EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: "local-observation-only"}, nil
}

type reviewPromptObserver struct{ calls int }

func (*reviewPromptObserver) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	return &gate.RunResult{Accepted: true}, nil
}
func (o *reviewPromptObserver) ObserveGatePromptCapabilities(context.Context, []string) (map[string][]string, func(context.Context) error, error) {
	o.calls++
	return map[string][]string{"lint": nil}, func(context.Context) error { return nil }, nil
}

// A gate evaluation record without a gate name is not a named gate and must not
// enter the observation's gate list.
func TestReviewObservationSkipsEmptyGateName(t *testing.T) {
	binding := executor.LeaseBinding{Run: fixtureRun("tok", "1"), ExecutionID: "exec", TaskID: "task", Lease: executor.LeaseRef{Token: "tok", Generation: "1"}}
	session, err := executor.NewRunEventSession(binding, reviewRecordingSink{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, payload := range []string{`{"gate_name":""}`, `{"gate_name":"lint"}`} {
		if _, err := session.Deliver(t.Context(), executor.RunEvent{Kind: "gate_evaluation", Payload: []byte(payload)}); err != nil {
			t.Fatal(err)
		}
	}
	lease := &executor.TaskLease{Run: binding.Run, LeaseToken: "tok", LeaseGeneration: "1", TaskID: "task", Workflow: &executor.WorkflowSpec{}}
	observation := buildRunObservation(lease, &runExecutionDeps{session: session}, nil)
	if len(observation.GateNames) != 1 || observation.GateNames[0] != "lint" {
		t.Fatalf("empty gate name admitted to observation: %v", observation.GateNames)
	}
}

// The guarded observer's admission check must honor its own context; an
// already-cancelled caller must not reach the observer at all.
func TestReviewPromptCapabilityObserveHonorsCancelledContext(t *testing.T) {
	binding := executor.LeaseBinding{Run: fixtureRun("tok", "1"), ExecutionID: "exec", TaskID: "task", Lease: executor.LeaseRef{Token: "tok", Generation: "1"}}
	h := newLeaseHandle(t.Context(), binding, nil, nil)
	defer h.Retire()
	session, err := executor.NewRunEventSession(binding, reviewRecordingSink{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	observer := &reviewPromptObserver{}
	gates, ok := newGuardedRunGates(observer, h, session).(GatePromptCapabilityObserver)
	if !ok {
		t.Fatal("guarded observer dropped the prompt capability port")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err = gates.ObserveGatePromptCapabilities(ctx, []string{"lint"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled context not honored: %v", err)
	}
	if observer.calls != 0 {
		t.Fatalf("observer called under cancelled context: %d", observer.calls)
	}
}

// The exported RunOnce seam must refuse a non-positive cadence at admission
// rather than panicking inside the standalone renewal ticker goroutine.
func TestReviewRunOnceRefusesNonPositiveCadence(t *testing.T) {
	defer func() {
		if recovered := recover(); recovered != nil {
			t.Fatalf("non-positive renewal cadence panicked: %v", recovered)
		}
	}()
	lease := executor.TaskLease{TaskID: "task", ExecutionID: "exec", LeaseToken: "grant", LeaseGeneration: "epoch", Run: fixtureRun("grant", "epoch")}
	runner := NewRunOnceExecutor(RunOnceConfig{Reporter: &wfMockBackend{}, Provisioner: &wfMockProvisioner{rootDir: t.TempDir()}, EngineFactory: func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }})
	_, err := runner.RunOnce(t.Context(), RunInput{Lease: lease, NextSequence: 1})
	var refusal *RunAdmissionError
	if !errors.As(err, &refusal) {
		t.Fatalf("non-positive renewal cadence not refused: %v", err)
	}
}

// The non-adopt capture mints the execution id and binds the handle to it, so an
// adopted handle never matches an incoming lease with an empty execution id.
func TestReviewAdoptRequiresCapturedExecutionID(t *testing.T) {
	lease := executor.TaskLease{Run: fixtureRun("tok", "1"), LeaseToken: "tok", LeaseGeneration: "1", TaskID: "task"}
	captured, h, err := captureRunExecution(t.Context(), &lease, nil, nil, false, func(context.Context, executor.LeaseLoss) {})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Retire()
	if captured.ExecutionID == "" {
		t.Fatal("capture did not mint an execution id")
	}
	if _, _, err := captureRunExecution(t.Context(), captured, nil, h, false, func(context.Context, executor.LeaseLoss) {}); err != nil {
		t.Fatalf("adopted captured copy refused: %v", err)
	}
	_, _, err = captureRunExecution(t.Context(), &lease, nil, h, false, func(context.Context, executor.LeaseLoss) {})
	var refusal *RunAdmissionError
	if !errors.As(err, &refusal) {
		t.Fatalf("empty execution id was adopted: %v", err)
	}
}
