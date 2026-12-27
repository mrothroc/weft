package adhoclease

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/executor"
)

// Reporter is the private physical TaskSource behind the shared LegacyEventSink.
// It acknowledges reports in host receipts; it owns no terminal selection, task
// lifecycle, gate evaluation or workflow interpreter.
type Reporter struct {
	store      *Store
	grant      Grant
	transition func(string, string) bool
}

// NewReporter captures a grant and optional workflow edge policy. State reports
// fail closed without a supplied policy; flat progress/audit need no workflow.
func (s *Store) NewReporter(g Grant, transition func(string, string) bool) *Reporter {
	return &Reporter{store: s, grant: g, transition: transition}
}
func (r *Reporter) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, errors.New("ad hoc reporter does not poll")
}
func (r *Reporter) report(ctx context.Context, kind string, value any) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || !binding.Equal(r.grant.Binding()) {
		return executor.ErrInvalidRunBinding
	}
	op, err := NewOperation(kind, value)
	if err != nil {
		return err
	}
	return r.store.ApplyLocal(ctx, r.grant, op)
}
func (r *Reporter) token(token string) error {
	if token != r.grant.Run.Lease.Token {
		return executor.ErrInvalidRunBinding
	}
	return nil
}
func (r *Reporter) AckTask(ctx context.Context, token string) error {
	if err := r.token(token); err != nil {
		return err
	}
	return r.report(ctx, "lease_ack", map[string]bool{"acknowledged": true})
}
func (r *Reporter) Progress(ctx context.Context, token string, percentage int, message string) error {
	if err := r.token(token); err != nil {
		return err
	}
	return r.report(ctx, "progress", struct {
		Percentage int
		Message    string
	}{percentage, message})
}
func (r *Reporter) Complete(ctx context.Context, token string, result executor.RunResult) error {
	if err := r.token(token); err != nil {
		return err
	}
	return r.report(ctx, "complete", result)
}
func (r *Reporter) Fail(ctx context.Context, token, reason string) error {
	if err := r.token(token); err != nil {
		return err
	}
	return r.report(ctx, "fail", failReport{Reason: reason})
}
func (r *Reporter) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	if err := r.token(token); err != nil {
		return err
	}
	return r.report(ctx, "escalate", event)
}
func (r *Reporter) EnterWorkflowState(ctx context.Context, token, from, to string) error {
	if err := r.token(token); err != nil {
		return err
	}
	if r.transition == nil || !r.transition(from, to) {
		return errors.New("state report is outside admitted workflow edges")
	}
	return r.report(ctx, "state_ack", struct{ From, To string }{from, to})
}
func (r *Reporter) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	if record.GateName == "" {
		return errors.New("gate audit requires a named evaluation")
	}
	return r.report(ctx, "gate_evaluation", record)
}
func (r *Reporter) RecordStepTiming(ctx context.Context, record executor.StepTimingRecord) error {
	if record.Name == "" || record.Kind == "" || record.StartedAt == "" || record.FinishedAt == "" {
		return errors.New("step timing requires name, kind and timestamps")
	}
	return r.report(ctx, "step_timing", record)
}

var _ executor.TaskSource = (*Reporter)(nil)
var _ executor.WorkflowStateReporter = (*Reporter)(nil)
var _ executor.GateEvaluationRecorder = (*Reporter)(nil)
var _ executor.StepTimingRecorder = (*Reporter)(nil)
