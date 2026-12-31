package worker

import (
	"context"
	"errors"
	"log/slog"
	"time"
	"wefthq.dev/weft/core/executor"
)

func (r *RunOnceExecutor) runBody(ctx context.Context, lease *executor.TaskLease, h *LeaseHandle, authority any, d *runExecutionDeps) error {
	slog.Info("executing task", "task_id", lease.TaskID, "engine", lease.RequiredEngine)

	var reconciler executor.WorkspaceResultReconciler
	if h != nil && d.workspace != nil && d.workspace.handle == h {
		reconciler = d.workspace
	}
	ctx = executor.WithWorkspaceActivityReconciliation(ctx, reconciler)

	if d.locker != nil && lease.TaskID != "" {
		err := d.locker.LockTask(ctx, lease.TaskID, r.config.LockerID)
		if h != nil && h.hostAdhoc && executor.RunDeadlineExceeded(ctx) &&
			(errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
			// The host already holds the reservation. Recheck that binding
			// under lease authority before settling an interrupted read.
			check, cancel := context.WithTimeout(h.Context(), executor.TerminalDrainBudget)
			err = d.locker.LockTask(check, lease.TaskID, r.config.LockerID)
			cancel()
		}
		if err != nil {
			if h == nil {
				return err
			} // Private unadmitted fixture compatibility.
			h.Lose(executor.LeaseLossCancelled, err)
			declineRunAdmission(ctx, authority, lease)
			return h.LossError()
		}
		defer func() {
			if h != nil && h.LossError() != nil {
				return
			}
			unlock, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = d.locker.UnlockTask(unlock, lease.TaskID, r.config.LockerID)
		}()
	}
	// The private unadmitted fixture entry has no preflight.
	if d.finalizer == nil {
		d.finalizer = r.newFinalizer(ctx, lease, h, d)
	}
	if executor.RunDeadlineExceeded(ctx) {
		return d.finalizer.FinishRun(ctx, context.DeadlineExceeded)
	}
	if lease.Workflow != nil {
		return r.runWorkflow(ctx, lease, d)
	}
	return r.runFlat(ctx, lease, d)
}
func (r *RunOnceExecutor) runWorkflow(ctx context.Context, lease *executor.TaskLease, d *runExecutionDeps) error {
	finalizer := d.finalizer
	provenance, err := d.workflow.runWithFinalizer(ctx, lease, finalizer)
	d.stageProvenance = provenance
	if err == nil {
		return nil
	}
	if receipt := finalizer.Receipt(); receipt.Kind == executor.TerminalReportComplete && executor.TerminalReportWasUnsubmitted(receipt.Err) {
		return err
	}
	var effectRecovery *executor.ExternalEffectRecoveryError
	if errors.As(err, &effectRecovery) {
		return err
	}
	var refusal *executor.TerminalReportError
	var handled *executor.HandledRunError
	var artifactRecovery *executor.ArtifactRecoveryError
	if errors.As(err, &artifactRecovery) {
		return &recoveryError{artifactRecovery}
	}
	var stateRecovery *executor.RunStateRecoveryError
	if errors.As(err, &stateRecovery) {
		return &recoveryError{stateRecovery}
	}
	var recovery *recoveryError
	var delivery *executor.WorkspaceResultRecoveryError
	var audit *executor.GateEvaluationRecoveryError
	if errors.As(err, &refusal) || errors.As(err, &handled) || errors.Is(err, executor.ErrExecutionTimeout) || errors.As(err, &recovery) || errors.As(err, &delivery) || errors.As(err, &audit) {
		return err
	}
	if cancelled := workerCancellationError(ctx, err); cancelled != nil {
		return cancelled
	}
	reason := workflowFailureReason(err)
	classification := error(&executor.HandledRunError{Reason: reason})
	var budget *executor.GateRunBudgetError
	if errors.As(err, &budget) {
		classification = budget.AcceptedResult()
	}
	var placementFailure *executor.ExecutionPlacementError
	if errors.As(err, &placementFailure) || executor.IsEngineSelectionError(err) {
		classification = errors.Join(classification, err)
	}
	var artifactFailure *executor.ArtifactError
	if errors.As(err, &artifactFailure) {
		classification = errors.Join(classification, err)
	}
	var ws *executor.WorkspaceProvisionError
	var publication *executor.FleetGitPublicationError
	if errors.As(err, &ws) || errors.As(err, &publication) {
		classification = errors.Join(classification, err)
	}
	return finalizer.Finalize(ctx, executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: reason}, CleanupErrorsFatal: true, AcceptedResult: classification})
}
func (r *RunOnceExecutor) runFlat(ctx context.Context, lease *executor.TaskLease, d *runExecutionDeps) error {
	engine, err := d.factory(lease.RequiredEngine)
	if err != nil {
		var refusal *executor.TerminalReportError
		if errors.As(err, &refusal) {
			return err
		}
		if executor.RunDeadlineExceeded(ctx) {
			return d.finalizer.FinishRun(ctx, err)
		}
		if cancelled := workerCancellationError(ctx, err); cancelled != nil {
			return cancelled
		}
		if executor.IsEngineSelectionError(err) {
			return d.finalizer.Finalize(ctx, executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: err.Error()}, AcceptedResult: errors.Join(&executor.HandledRunError{Reason: err.Error()}, err)})
		}
		reason := "ENGINE_CREATION_FAILED: " + err.Error()
		return d.finalizer.Finalize(ctx, executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: reason}, AcceptedResult: &executor.HandledRunError{Reason: "ENGINE_CREATION_FAILED"}})
	}
	runtime := executor.NewRunnerRuntime(*lease, d.provisioner, engine, newRuntimeGateRunner(lease, d.gates, d.workspace, d.workflow), d.source).WithMetrics(d.metrics)
	runtime.SetCheckpointStore(d.checkpoints)
	runtime.SetGateRetryConfig(d.gateRetryMax, d.gateRetryBaseDelay)
	return runtime.RunWithFinalizer(ctx, d.finalizer)
}
func (r *RunOnceExecutor) newFinalizer(ctx context.Context, lease *executor.TaskLease, h *LeaseHandle, d *runExecutionDeps) *executor.RunFinalizer {
	var admission executor.TerminalAdmission
	if h != nil {
		admission = h
	}
	return executor.NewRunFinalizer(ctx, executor.RunFinalizerConfig{Lease: *lease, Source: d.source, Admission: admission, Provisioner: d.provisioner, Checkpoints: d.checkpoints})
}
