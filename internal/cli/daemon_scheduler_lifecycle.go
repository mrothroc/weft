package cli

import (
	"context"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/queuecontract"
	"wefthq.dev/weft/internal/daemon/scheduler"
)

func (b *pluginLifecycleBackend) schedulerCommand(ctx context.Context, task string, c daemonproto.SchedulerLifecycleCommand, out *daemonproto.SchedulerLifecycleApplyResult) error {
	if err := b.router.ValidateBindings("scheduler lifecycle capture"); err != nil {
		return err
	}
	w, ok := queuecontract.AcquisitionFromContext(ctx)
	if !ok || w.Item.Key != task {
		return daemonproto.ErrorWithKind("CONFLICT", "scheduler acquisition capture required", daemonproto.ErrorKindLifecycleRequired)
	}
	return b.applySchedulerCommand(ctx, hostproto.SchedulerAcquisitionFromLease(w), c, out)
}
func (b *pluginLifecycleBackend) applySchedulerCommand(ctx context.Context, a daemonproto.SchedulerAcquisition, c daemonproto.SchedulerLifecycleCommand, out *daemonproto.SchedulerLifecycleApplyResult) error {
	if err := b.router.ValidateBindings("scheduler lifecycle command"); err != nil {
		return err
	}
	id := queuecontract.EffectIDFromContext(ctx)
	if id == "" {
		id = uuid.NewString()
	}
	digest, err := daemonproto.SchedulerLifecycleCommandDigest(a, c)
	if err != nil {
		return err
	}
	params := daemonproto.SchedulerLifecycleApplyParams{Version: 1, Acquisition: a, EffectID: id, CommandDigest: digest, Command: c}
	var result daemonproto.SchedulerLifecycleApplyResult
	if err = b.route(ctx, daemonproto.MethodSchedulerLifecycleApply, params, &result); err != nil {
		return err
	}
	if out != nil {
		*out = result
	}
	return nil
}
func (b *pluginLifecycleBackend) EscalateTask(ctx context.Context, task string, e executor.EscalationEvent) error {
	e.Question, e.Options = scheduler.EscalationQuestionOptions(e)
	return b.schedulerCommand(ctx, task, daemonproto.SchedulerLifecycleCommand{Kind: "escalate", Event: &e}, nil)
}
