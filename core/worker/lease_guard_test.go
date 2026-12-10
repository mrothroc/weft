package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type guardTestSource struct {
	calls atomic.Int32
	fail  error
	t     *testing.T
}

func (s *guardTestSource) record(ctx context.Context) error {
	s.calls.Add(1)
	if binding, ok := executor.LeaseBindingFromContext(ctx); !ok || !binding.Equal(lossTestBinding()) {
		s.t.Error("write did not carry exact captured binding")
	}
	return s.fail
}
func (s *guardTestSource) AckTask(ctx context.Context, _ string) error { return s.record(ctx) }
func (s *guardTestSource) Progress(ctx context.Context, _ string, _ int, _ string) error {
	return s.record(ctx)
}
func (s *guardTestSource) Complete(ctx context.Context, _ string, _ executor.RunResult) error {
	return s.record(ctx)
}
func (s *guardTestSource) Fail(ctx context.Context, _, _ string) error { return s.record(ctx) }
func (s *guardTestSource) Escalate(ctx context.Context, _ string, _ executor.EscalationEvent) error {
	return s.record(ctx)
}

type guardTestOutput struct{ base *guardTestSource }

func (s guardTestOutput) ReportOutput(ctx context.Context, _, _ string) error {
	return s.base.record(ctx)
}

type guardTestState struct{ base *guardTestSource }

func (s guardTestState) EnterWorkflowState(ctx context.Context, _, _, _ string) error {
	return s.base.record(ctx)
}

type guardTestAudit struct{ base *guardTestSource }

func (s guardTestAudit) RecordGateEvaluation(ctx context.Context, _ executor.GateEvaluationRecord) error {
	return s.base.record(ctx)
}

func TestLeaseGuardNoWritesAfterLoss(t *testing.T) {
	base := &guardTestSource{t: t}
	full := struct {
		*guardTestSource
		guardTestOutput
		guardTestState
		guardTestAudit
	}{base, guardTestOutput{base}, guardTestState{base}, guardTestAudit{base}}
	handle := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
	defer handle.Retire()
	source := guardTaskSource(full, handle)
	ctx := context.WithoutCancel(handle.Context())
	if err := source.Progress(ctx, "secret-token", 10, "ready"); err != nil {
		t.Fatal(err)
	}
	handle.Lose(executor.LeaseLossExpired, nil)
	operations := map[string]func() error{
		"ack":      func() error { return source.AckTask(ctx, "secret-token") },
		"progress": func() error { return source.Progress(ctx, "secret-token", 20, "late") },
		"output":   func() error { return source.(executor.OutputReporter).ReportOutput(ctx, "secret-token", "late") },
		"state": func() error {
			return source.(executor.WorkflowStateReporter).EnterWorkflowState(ctx, "secret-token", "run", "done")
		},
		"audit": func() error {
			return source.(executor.GateEvaluationRecorder).RecordGateEvaluation(ctx, executor.GateEvaluationRecord{TaskID: "task-a"})
		},
		"complete": func() error { return source.Complete(ctx, "secret-token", executor.RunResult{}) },
		"fail":     func() error { return source.Fail(ctx, "secret-token", "late") },
		"escalate": func() error { return source.Escalate(ctx, "secret-token", executor.EscalationEvent{}) },
	}
	for name, operation := range operations {
		if err := operation(); !errors.Is(err, executor.ErrLeaseLost) {
			t.Errorf("%s did not preserve loss: %v", name, err)
		}
	}
	if base.calls.Load() != 1 {
		t.Fatalf("guard admitted gate/progress or terminal write after loss: calls=%d; want 1", base.calls.Load())
	}
}

func TestLeaseGuardReporterCapabilities(t *testing.T) {
	base := &guardTestSource{t: t}
	for bits := 0; bits < 8; bits++ {
		handle := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
		source := guardTaskSource(guardCapabilitySource(base, bits), handle)
		_, output := source.(executor.OutputReporter)
		_, state := source.(executor.WorkflowStateReporter)
		_, audit := source.(executor.GateEvaluationRecorder)
		if output != (bits&1 != 0) || state != (bits&2 != 0) || audit != (bits&4 != 0) {
			t.Errorf("capabilities changed for mask %d: output=%t state=%t audit=%t", bits, output, state, audit)
		}
		handle.Retire()
	}
}

func guardCapabilitySource(base *guardTestSource, bits int) executor.TaskSource {
	output, state, audit := guardTestOutput{base}, guardTestState{base}, guardTestAudit{base}
	switch bits {
	case 1:
		return struct {
			*guardTestSource
			guardTestOutput
		}{base, output}
	case 2:
		return struct {
			*guardTestSource
			guardTestState
		}{base, state}
	case 3:
		return struct {
			*guardTestSource
			guardTestOutput
			guardTestState
		}{base, output, state}
	case 4:
		return struct {
			*guardTestSource
			guardTestAudit
		}{base, audit}
	case 5:
		return struct {
			*guardTestSource
			guardTestOutput
			guardTestAudit
		}{base, output, audit}
	case 6:
		return struct {
			*guardTestSource
			guardTestState
			guardTestAudit
		}{base, state, audit}
	case 7:
		return struct {
			*guardTestSource
			guardTestOutput
			guardTestState
			guardTestAudit
		}{base, output, state, audit}
	default:
		return base
	}
}

func TestLeaseGuardTerminalConfirmationAndRefusal(t *testing.T) {
	for _, fail := range []bool{false, true} {
		base := &guardTestSource{t: t}
		handle := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
		if fail {
			base.fail = &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: "execution-a", TaskID: "task-a", Lease: lossTestBinding().Lease, Reason: executor.LeaseLossOwnerMismatch}}
		}
		source := guardTaskSource(base, handle)
		err := source.Complete(context.Background(), "secret-token", executor.RunResult{})
		if fail {
			if !errors.Is(err, executor.ErrLeaseLost) || handle.CanCleanup() {
				t.Fatalf("ownership refusal lost classification or allowed cleanup: %v", err)
			}
		} else {
			if err != nil || !handle.CanCleanup() || handle.Active() {
				t.Fatalf("healthy completion did not settle/confirm: %v", err)
			}
			if err := source.Progress(context.Background(), "secret-token", 50, "late"); err == nil {
				t.Fatal("settled lease admitted ordinary effect")
			}
		}
		handle.Retire()
	}
	// A confirmed sole Fail prohibits any successor report.
	base := &guardTestSource{t: t}
	handle := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
	defer handle.Retire()
	source := guardTaskSource(base, handle)
	if err := source.Fail(context.Background(), "secret-token", "failed"); err != nil {
		t.Fatal(err)
	}
	if err := source.Escalate(context.Background(), "secret-token", executor.EscalationEvent{}); err == nil {
		t.Fatal("report continuation admitted")
	}
	if err := source.Complete(context.Background(), "secret-token", executor.RunResult{}); err == nil {
		t.Fatal("second terminal sequence admitted")
	}
	if base.calls.Load() != 1 {
		t.Fatalf("terminal sequence calls=%d; want 1", base.calls.Load())
	}
}

func TestLeaseGuardEngineAndGates(t *testing.T) {
	handle := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
	defer handle.Retire()
	var engines, gates atomic.Int32
	engine := guardEngine(guardTestEngine{calls: &engines, run: func() { handle.Lose(executor.LeaseLossExpired, nil) }}, handle)
	_, err := engine.Execute(context.Background(), executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute}, nil)
	if !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("engine return did not recheck loss: %v", err)
	}
	_, err = engine.Execute(context.Background(), executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute}, nil)
	if !errors.Is(err, executor.ErrLeaseLost) || engines.Load() != 1 {
		t.Fatal("lost lease admitted an executor retry")
	}
	runner := guardedGates{runner: guardTestGates{calls: &gates}, handle: handle}
	if _, err := runner.RunGates(context.Background(), nil, gate.StageOutput{}); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("gate did not preserve loss: %v", err)
	}
	if gates.Load() != 0 {
		t.Fatal("guard admitted gate/progress or terminal write after loss")
	}
}

type guardTestEngine struct {
	calls *atomic.Int32
	run   func()
}

func (e guardTestEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	e.calls.Add(1)
	if e.run != nil {
		e.run()
	}
	return gate.StageOutput{}, nil
}

type guardTestGates struct{ calls *atomic.Int32 }

func (g guardTestGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	g.calls.Add(1)
	return &gate.RunResult{}, nil
}

func TestLeaseGuardPreservesRecoveryWrappers(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		handle := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
		lost := &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: "execution-a", TaskID: "task-a", Lease: lossTestBinding().Lease, Reason: executor.LeaseLossOwnerMismatch}}
		base := &guardTestSource{t: t}
		if terminal {
			base.fail = &executor.TerminalReportError{Report: executor.TerminalReportFail, Err: lost}
		} else {
			base.fail = &executor.GateEvaluationRecoveryError{Err: lost}
		}
		err := guardTaskSource(base, handle).Progress(context.Background(), "secret-token", 10, "working")
		if terminal {
			var refusal *executor.TerminalReportError
			if !errors.As(err, &refusal) {
				t.Errorf("guard erased real terminal refusal: %v", err)
			}
		} else {
			var audit *executor.GateEvaluationRecoveryError
			if !errors.As(err, &audit) {
				t.Errorf("guard erased audit recovery wrapper: %v", err)
			}
		}
		if !errors.Is(err, executor.ErrLeaseLost) {
			t.Fatal("wrapper erased lease loss")
		}
		handle.Retire()
	}
}

func TestLeaseGuardNoGateAfterLoss(t *testing.T) {
	handle := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
	defer handle.Retire()
	var calls atomic.Int32
	runner := guardedGates{runner: guardTestGates{calls: &calls}, handle: handle}
	if _, err := runner.RunGates(context.Background(), nil, gate.StageOutput{}); err != nil {
		t.Fatal(err)
	}
	handle.Lose(executor.LeaseLossExpired, nil)
	if _, err := runner.RunGates(context.Background(), nil, gate.StageOutput{}); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("gate lost classification: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("guard admitted gate/progress or terminal write after loss: calls=%d; want 1", calls.Load())
	}
}

type guardTestTail struct{}

func (guardTestTail) OutputTail() string { return "tail" }

func TestLeaseGuardTailCapabilityAndUnconfirmedTerminal(t *testing.T) {
	handle := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
	defer handle.Retire()
	var calls atomic.Int32
	plain := guardTestEngine{calls: &calls}
	if _, ok := guardEngine(plain, handle).(executor.OutputTailer); ok {
		t.Fatal("guard advertised absent output tail")
	}
	withTail := struct {
		guardTestEngine
		guardTestTail
	}{plain, guardTestTail{}}
	if tailer, ok := guardEngine(withTail, handle).(executor.OutputTailer); !ok || tailer.OutputTail() != "tail" {
		t.Fatal("guard discarded existing output tail")
	}
	base := &guardTestSource{t: t, fail: errors.New("unconfirmed delivery")}
	source := guardTaskSource(base, handle)
	if err := source.Complete(context.Background(), "secret-token", executor.RunResult{}); err == nil {
		t.Fatal("unconfirmed completion accepted")
	}
	if handle.CanCleanup() {
		t.Fatal("unconfirmed completion permitted checkpoint deletion")
	}
	if err := source.Escalate(context.Background(), "secret-token", executor.EscalationEvent{}); err == nil {
		t.Fatal("refusal admitted a second report")
	}
	if base.calls.Load() != 1 {
		t.Fatal("refusal submitted a second report")
	}
}

func TestLeaseGuardRecoveryWrapperRacingLoss(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		handle := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
		var cause error
		if terminal {
			cause = &executor.TerminalReportError{Report: executor.TerminalReportFail, Err: context.Canceled}
		} else {
			cause = &executor.GateEvaluationRecoveryError{Err: context.Canceled}
		}
		engine := guardEngine(guardRecoveryEngine{handle: handle, err: cause}, handle)
		_, err := engine.Execute(context.Background(), executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute}, nil)
		if terminal {
			var refusal *executor.TerminalReportError
			if !errors.As(err, &refusal) {
				t.Errorf("racing loss erased real terminal refusal: %v", err)
			}
		} else {
			var audit *executor.GateEvaluationRecoveryError
			if !errors.As(err, &audit) {
				t.Errorf("racing loss erased audit recovery: %v", err)
			}
		}
		handle.Retire()
	}
}

type guardRecoveryEngine struct {
	handle *LeaseHandle
	err    error
}

func (e guardRecoveryEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	e.handle.Lose(executor.LeaseLossExpired, nil)
	return gate.StageOutput{}, e.err
}

func TestLeaseGuardCancelsAdmittedDetachedWrite(t *testing.T) {
	handle := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
	defer handle.Retire()
	entered := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- handle.ordinary(context.WithoutCancel(handle.Context()), func(ctx context.Context) error {
			close(entered)
			<-ctx.Done()
			return context.Cause(ctx)
		})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("detached write did not enter")
	}
	handle.Lose(executor.LeaseLossExpired, nil)
	select {
	case err := <-result:
		if !errors.Is(err, executor.ErrLeaseLost) {
			t.Fatalf("admitted detached write lost cancellation cause: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("loss did not cancel admitted detached write")
	}
}
