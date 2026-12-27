package worker

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
)

// boundCall retains caller values/deadlines and attaches immutable identity.
// Even a detached caller is cancelled when its captured execution loses authority.
func (h *LeaseHandle) boundCall(ctx context.Context) (context.Context, func()) {
	return h.boundEventCall(ctx, "")
}

// boundEventCall leaves bounded retention to RunFinalizer.retain after
// confirmation. The checkpoint and workspace sink adapters emit these three
// required events. WithoutCancel preserves the prepared delivery value even
// when retain has replaced its deadline. All other calls keep the delivery cap.
func (h *LeaseHandle) boundEventCall(ctx context.Context, requiredKind string) (context.Context, func()) {
	deadlineCancel := func() {}
	if delivery, ok := ctx.Value(deliveryCapabilityKey{}).(*preparedDelivery); ok && delivery.handle == h {
		_, bounded := ctx.Deadline()
		retention := requiredKind == "checkpoint_clear" || requiredKind == "recovery_hold" || requiredKind == "workspace_disposition"
		if !retention || !bounded || !h.outcome.Confirmed() {
			ctx, deadlineCancel = context.WithDeadline(ctx, delivery.deadline)
		}
	}
	ctx, cancel := context.WithCancelCause(executor.WithLeaseBinding(ctx, h.binding))
	stop := context.AfterFunc(h.ctx, func() { cancel(context.Cause(h.ctx)) })
	if h.ctx.Err() != nil {
		cancel(context.Cause(h.ctx))
	}
	return ctx, func() { stop(); cancel(context.Canceled); deadlineCancel() }
}

func (h *LeaseHandle) observeRefusal(err error) {
	var lost *executor.LeaseLostError
	if errors.As(err, &lost) && lost.Loss.ExecutionID == h.binding.ExecutionID && lost.Loss.TaskID == h.binding.TaskID && lost.Loss.Lease == h.binding.Lease {
		h.Lose(lost.Loss.Reason, err)
	}
}

func (h *LeaseHandle) ordinary(ctx context.Context, call func(context.Context) error) error {
	if err := h.Check(); err != nil {
		return err
	}
	callCtx, done := h.boundCall(ctx)
	defer done()
	err := call(callCtx)
	h.observeRefusal(err)
	var terminal *executor.TerminalReportError
	var audit *executor.GateEvaluationRecoveryError
	if errors.As(err, &terminal) || errors.As(err, &audit) {
		return err
	}
	if lost := h.Check(); lost != nil {
		return lost
	}
	return err
}

type guardedSource struct {
	source executor.TaskSource
	handle *LeaseHandle
}

func (s *guardedSource) tokenCall(ctx context.Context, token string, call func(context.Context) error) error {
	if token != s.handle.binding.Lease.Token {
		return errors.New("lease token does not match captured acquisition")
	}
	return s.handle.ordinary(ctx, call)
}

func (s *guardedSource) AckTask(ctx context.Context, token string) error {
	return s.tokenCall(ctx, token, func(ctx context.Context) error { return s.source.AckTask(ctx, token) })
}
func (s *guardedSource) Progress(ctx context.Context, token string, percentage int, message string) error {
	if token != s.handle.binding.Lease.Token {
		return errors.New("lease token does not match captured acquisition")
	}
	return s.handle.finalNotification(ctx, nil, &executor.TerminalProgress{Percentage: percentage, Message: message}, func(ctx context.Context) error { return s.source.Progress(ctx, token, percentage, message) })
}

// unsubmittedTerminalReport distinguishes local admission denial from a
// provider refusal of an actual terminal submission.
type unsubmittedTerminalReport struct{ error }

func (e *unsubmittedTerminalReport) Unwrap() error                   { return e.error }
func (e *unsubmittedTerminalReport) TerminalReportUnsubmitted() bool { return true }

func (s *guardedSource) terminal(ctx context.Context, token string, kind executor.TerminalReportKind, call func(context.Context) error) error {
	if token != s.handle.binding.Lease.Token {
		return errors.New("lease token does not match captured acquisition")
	}
	if err := s.handle.beginTerminal(kind); err != nil {
		if errors.Is(err, executor.ErrLeaseLost) {
			return &unsubmittedTerminalReport{error: err}
		}
		return err
	}
	callCtx, done := s.handle.boundCall(ctx)
	defer done()
	err := call(callCtx)
	s.handle.observeRefusal(err)
	if err != nil {
		if s.handle.delivery != nil {
			s.handle.delivery.Publish(err)
		}
		return executor.TerminalReportFailure(kind, err)
	}
	confirmErr := s.handle.ConfirmTerminal()
	// A received nil acknowledgment is accepted delivery, even if cancellation
	// independently closed admission. Do not fabricate a terminal refusal.
	if errors.Is(confirmErr, executor.ErrLeaseLost) {
		return nil
	}
	return confirmErr
}

func (s *guardedSource) Complete(ctx context.Context, token string, result executor.RunResult) error {
	if err := s.handle.deliveryReport(ctx, executor.TerminalPayload{Kind: executor.TerminalReportComplete, Result: result}); err != nil {
		return err
	}
	return s.terminal(ctx, token, executor.TerminalReportComplete, func(ctx context.Context) error { return s.source.Complete(ctx, token, result) })
}
func (s *guardedSource) Fail(ctx context.Context, token, reason string) error {
	if err := s.handle.deliveryReport(ctx, executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: reason}); err != nil {
		return err
	}
	return s.terminal(ctx, token, executor.TerminalReportFail, func(ctx context.Context) error { return s.source.Fail(ctx, token, reason) })
}
func (s *guardedSource) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	if err := s.handle.deliveryReport(ctx, executor.TerminalPayload{Kind: executor.TerminalReportEscalate, Event: event}); err != nil {
		return err
	}
	return s.terminal(ctx, token, executor.TerminalReportEscalate, func(ctx context.Context) error { return s.source.Escalate(ctx, token, event) })
}

type guardedOutput struct {
	base     *guardedSource
	reporter executor.OutputReporter
}

func (s *guardedOutput) ReportOutput(ctx context.Context, token, output string) error {
	return s.base.tokenCall(ctx, token, func(ctx context.Context) error { return s.reporter.ReportOutput(ctx, token, output) })
}

type guardedState struct {
	base     *guardedSource
	reporter executor.WorkflowStateReporter
}

func (s *guardedState) EnterWorkflowState(ctx context.Context, token, from, state string) error {
	if token != s.base.handle.binding.Lease.Token {
		return errors.New("lease token does not match captured acquisition")
	}
	return s.base.handle.finalNotification(ctx, &executor.TerminalEntry{From: from, State: state}, nil, func(ctx context.Context) error { return s.reporter.EnterWorkflowState(ctx, token, from, state) })
}

type guardedAudit struct {
	base     *guardedSource
	recorder executor.GateEvaluationRecorder
}

type guardedStepTiming struct {
	base *guardedSource
	port executor.StepTimingRecorder
}

func (s *guardedStepTiming) RecordStepTiming(ctx context.Context, record executor.StepTimingRecord) error {
	return s.base.handle.ordinary(ctx, func(ctx context.Context) error { return s.port.RecordStepTiming(ctx, record) })
}

func guardStepTiming(source executor.TaskSource, handle *LeaseHandle) executor.StepTimingRecorder {
	port, ok := source.(executor.StepTimingRecorder)
	if !ok {
		return nil
	}
	return &guardedStepTiming{base: &guardedSource{source, handle}, port: port}
}

func (s *guardedAudit) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	if record.TaskID != s.base.handle.binding.TaskID {
		return errors.New("audit task does not match captured acquisition")
	}
	return s.base.handle.ordinary(ctx, func(ctx context.Context) error { return s.recorder.RecordGateEvaluation(ctx, record) })
}

// guardTaskSource preserves both present and absent optional capabilities. A
// missing audit/state/output provider cannot acquire an implicit success path.
func guardTaskSource(source executor.TaskSource, handle *LeaseHandle) (guarded executor.TaskSource) {
	defer func() {
		if port, ok := source.(executor.ProcessDrainReporter); ok {
			guarded = executor.PreserveProcessDrainPort(guarded, &guardedDrainSource{base: &guardedSource{source, handle}, port: port})
		}
	}()
	base := &guardedSource{source: source, handle: handle}
	output, hasOutput := source.(executor.OutputReporter)
	state, hasState := source.(executor.WorkflowStateReporter)
	audit, hasAudit := source.(executor.GateEvaluationRecorder)
	out := &guardedOutput{base: base, reporter: output}
	entry := &guardedState{base: base, reporter: state}
	record := &guardedAudit{base: base, recorder: audit}
	switch {
	case hasOutput && hasState && hasAudit:
		return struct {
			*guardedSource
			*guardedOutput
			*guardedState
			*guardedAudit
		}{base, out, entry, record}
	case hasOutput && hasState:
		return struct {
			*guardedSource
			*guardedOutput
			*guardedState
		}{base, out, entry}
	case hasOutput && hasAudit:
		return struct {
			*guardedSource
			*guardedOutput
			*guardedAudit
		}{base, out, record}
	case hasState && hasAudit:
		return struct {
			*guardedSource
			*guardedState
			*guardedAudit
		}{base, entry, record}
	case hasOutput:
		return struct {
			*guardedSource
			*guardedOutput
		}{base, out}
	case hasState:
		return struct {
			*guardedSource
			*guardedState
		}{base, entry}
	case hasAudit:
		return struct {
			*guardedSource
			*guardedAudit
		}{base, record}
	default:
		return base
	}
}

type guardedEngine struct {
	engine executor.RuntimeEngine
	handle *LeaseHandle
}

func (e *guardedEngine) Execute(ctx context.Context, lease executor.TaskLease, workspace *executor.Workspace) (output gate.StageOutput, err error) {
	err = e.handle.ordinary(ctx, func(ctx context.Context) error { output, err = e.engine.Execute(ctx, lease, workspace); return err })
	return output, err
}

type guardedTailEngine struct {
	*guardedEngine
	tailer executor.OutputTailer
}

func (e *guardedTailEngine) OutputTail() string { return e.tailer.OutputTail() }
func guardEngine(engine executor.RuntimeEngine, handle *LeaseHandle) executor.RuntimeEngine {
	base := &guardedEngine{engine: engine, handle: handle}
	if tailer, ok := engine.(executor.OutputTailer); ok {
		return &guardedTailEngine{guardedEngine: base, tailer: tailer}
	}
	return base
}

type guardedGates struct {
	runner executor.GateRunnerIface
	handle *LeaseHandle
}

func (g guardedGates) RunGates(ctx context.Context, names []string, output gate.StageOutput) (result *gate.RunResult, err error) {
	err = g.handle.ordinary(ctx, func(ctx context.Context) error {
		if !g.handle.hostAdhoc {
			ctx = transport.WithRequiredGateCredential(ctx)
			if runner, ok := g.runner.(delegatedGateRunner); ok {
				result, err = runner.RunGatesWithCredential(ctx, names, output, g.handle.readGateCredential)
				return err
			}
		}
		result, err = g.runner.RunGates(ctx, names, output)
		return err
	})
	return result, err
}

type guardedDrainSource struct {
	base *guardedSource
	port executor.ProcessDrainReporter
}

func (s *guardedDrainSource) FailWithDrain(ctx context.Context, token, reason string, d executor.DrainEvidence) error {
	if err := s.base.handle.deliveryReport(ctx, executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: reason, ProcessDrain: executor.CloneDrainEvidence(&d)}); err != nil {
		return err
	}
	return s.base.terminal(ctx, token, executor.TerminalReportFail, func(ctx context.Context) error { return s.port.FailWithDrain(ctx, token, reason, d) })
}
func (s *guardedDrainSource) EscalateWithDrain(ctx context.Context, token string, event executor.EscalationEvent, d executor.DrainEvidence) error {
	if err := s.base.handle.deliveryReport(ctx, executor.TerminalPayload{Kind: executor.TerminalReportEscalate, Event: event, ProcessDrain: executor.CloneDrainEvidence(&d)}); err != nil {
		return err
	}
	return s.base.terminal(ctx, token, executor.TerminalReportEscalate, func(ctx context.Context) error { return s.port.EscalateWithDrain(ctx, token, event, d) })
}
