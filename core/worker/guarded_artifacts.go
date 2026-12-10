package worker

import (
	"context"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

type guardedArtifactHooks struct {
	hooks   executor.ArtifactHooks
	handle  *LeaseHandle
	session *executor.RunEventSession
}

func guardArtifactHooks(h executor.ArtifactHooks, l *LeaseHandle, s *executor.RunEventSession) executor.ArtifactHooks {
	if !executor.ArtifactHooksAvailable(h) {
		return nil
	}
	base := guardedArtifactHooks{h, l, s}
	if planner, ok := h.(executor.ArtifactStagePlanner); ok {
		return guardedArtifactPlanner{base, planner}
	}
	return base
}
func (h guardedArtifactHooks) check() error {
	if err := h.session.CheckWorkflowEffects(); err != nil {
		return err
	}
	return h.handle.Check()
}
func (h guardedArtifactHooks) Contract(ctx context.Context) error {
	if err := h.check(); err != nil {
		return err
	}
	bound, done := h.handle.boundCall(ctx)
	defer done()
	err := h.hooks.Contract(bound)
	if loss := h.check(); loss != nil {
		return loss
	}
	return err
}
func (h guardedArtifactHooks) Invoke(ctx context.Context, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	if err := h.check(); err != nil {
		return executor.ArtifactAck{}, err
	}
	bound, done := h.handle.boundCall(ctx)
	defer done()
	ack, err := h.hooks.Invoke(bound, r)
	if loss := h.check(); loss != nil {
		return ack, &executor.ArtifactRecoveryError{Err: loss}
	}
	return ack, err
}

type guardedArtifactPlanner struct {
	guardedArtifactHooks
	planner executor.ArtifactStagePlanner
}

func (h guardedArtifactPlanner) PlanArtifactStage(ctx context.Context, state process.State, b executor.ArtifactBinding, record executor.RunState) (executor.ArtifactStagePlan, error) {
	if err := h.check(); err != nil {
		return executor.ArtifactStagePlan{}, err
	}
	bound, done := h.handle.boundCall(ctx)
	defer done()
	plan, err := h.planner.PlanArtifactStage(bound, state, b, record)
	if loss := h.check(); loss != nil {
		return plan, loss
	}
	return plan, err
}
