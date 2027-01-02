// Host reporting projects the shared runner through the task-policy attachment.
// It never chooses terminal outcomes or owns workflow policy; reports require
// the captured run binding and the plugin admits the requested effect.

package taskcoord

import (
	"context"
	"errors"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// Reporter projects the seam's physical reports through the policy attachment;
// terminal selection and the result envelope remain owned by RunFinalizer.
type Reporter struct {
	adapter *Adapter
	local   executor.TaskSource
}

func (r *Reporter) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, errors.New("ad hoc reporter does not poll")
}
func (r *Reporter) report(ctx context.Context, token, kind string, command any) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || !binding.Equal(r.adapter.Grant.Binding()) || token != binding.Lease.Token {
		return executor.ErrInvalidRunBinding
	}
	p, err := r.adapter.Request(kind, command)
	if err != nil {
		return err
	}
	receipt, err := r.adapter.Execute(ctx, p)
	if err == nil && receipt.Implementation != nil {
		r.adapter.Implementation.Store(receipt.Implementation)
	}
	return err
}
func (r *Reporter) AckTask(ctx context.Context, token string) error {
	return r.local.AckTask(ctx, token)
}
func (r *Reporter) Progress(ctx context.Context, token string, percentage int, message string) error {
	return r.report(ctx, token, "progress", map[string]any{"percentage": percentage, "message": message})
}
func (r *Reporter) Complete(ctx context.Context, token string, result executor.RunResult) error {
	return r.report(ctx, token, "complete", map[string]any{"message": result.Output, "result": result})
}
func (r *Reporter) Fail(ctx context.Context, token, reason string) error {
	cmd := daemonproto.TaskAdhocCommand{Message: reason}
	if r.adapter.CrashEvidence != nil {
		cmd.Crash = r.adapter.CrashEvidence(ctx)
	}
	return r.report(ctx, token, "fail", cmd)
}
func (r *Reporter) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	if event.TaskID == "" {
		event.TaskID = r.adapter.Grant.TaskRef
	}
	message := event.Reason
	return r.report(ctx, token, "escalate", daemonproto.TaskAdhocCommand{Message: message, Event: &event})
}
func (r *Reporter) EnterWorkflowState(ctx context.Context, token, from, to string) error {
	return r.report(ctx, token, "state", map[string]any{"from": from, "state": to})
}
func (r *Reporter) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	record, err := r.adapter.GateAudit.Project(record)
	if err != nil {
		return err
	}
	return r.report(ctx, r.adapter.Grant.Run.Lease.Token, "gate", map[string]any{"gate": record})
}
func (r *Reporter) RecordStepTiming(ctx context.Context, record executor.StepTimingRecord) error {
	local, ok := r.local.(executor.StepTimingRecorder)
	if !ok {
		return errors.New("step timing recorder unavailable")
	}
	return local.RecordStepTiming(ctx, record)
}

var _ executor.TaskSource = (*Reporter)(nil)
var _ executor.WorkflowStateReporter = (*Reporter)(nil)
var _ executor.GateEvaluationRecorder = (*Reporter)(nil)
var _ executor.StepTimingRecorder = (*Reporter)(nil)
