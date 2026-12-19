package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// errWorkflowGateRetryExhausted is a sentinel error indicating all gate retry
// attempts were exhausted due to repeated timeouts.
var errWorkflowGateRetryExhausted = errors.New("workflow gate retry budget exhausted")

// SetGateRetryConfig configures the gate timeout retry budget and base delay.
// Must be called before RunWorkflow.
func (w *WorkflowRunner) SetGateRetryConfig(max int, baseDelay time.Duration) {
	w.gateRetryMax = max
	w.gateRetryBaseDelay = baseDelay
}

// SetRetryWaitFunc overrides the wait function used for gate retry backoff.
// Intended for testing to avoid real delays or capture computed delays.
func (w *WorkflowRunner) SetRetryWaitFunc(fn func(context.Context, time.Duration) error) {
	w.retryWaitFunc = fn
}

func (w *WorkflowRunner) getGateRetryMax() int {
	if w.gateRetryMax > 0 {
		return w.gateRetryMax
	}
	return executor.DefaultGateRetryMax
}

func (w *WorkflowRunner) getGateRetryBaseDelay() time.Duration {
	if w.gateRetryBaseDelay > 0 {
		return w.gateRetryBaseDelay
	}
	return executor.DefaultGateRetryBaseDelay
}

func (w *WorkflowRunner) getRetryWaitFunc() func(context.Context, time.Duration) error {
	if w.retryWaitFunc != nil {
		return w.retryWaitFunc
	}
	return executor.WaitForRetryBackoff
}

// retryWorkflowGate wraps a single gate's RunGates call with timeout retry.
// If the gate times out, it saves a checkpoint and retries with exponential
// backoff. Gate retries do NOT consume the revision budget.
//
// Returns:
//   - (*gate.RunResult, nil) on success
//   - (nil, errWorkflowGateRetryExhausted) when all retries exhausted
//   - (nil, err) for non-timeout errors
func (w *WorkflowRunner) retryWorkflowGate(
	ctx context.Context,
	state string,
	gateName string,
	gateOutput gate.StageOutput,
	lease *executor.TaskLease,
	workspace *executor.Workspace,
	passedGates []gate.GateResult,
	attempt int,
	progressPct int,
	plan *gateSequencePlan,
) (*gate.RunResult, error) {
	ctx, dispatch, err := w.beginGateDispatch(ctx, lease, workspace, state, gateName, gateOutput, passedGates, attempt, plan)
	if err != nil {
		return nil, err
	}
	result, err := w.gateRunner.RunGates(ctx, []string{gateName}, gateOutput)
	err = dispatch.Finish(ctx, err)
	if err == nil {
		return result, nil
	}
	var blocked *executor.GateInvocationBlockedError
	if errors.As(err, &blocked) {
		return nil, err
	}

	if errors.Is(err, gate.ErrEvaluationBudgetExhausted) || gate.ClassifyEvaluationError(ctx, err) != "evaluation_deadline" {
		return nil, err
	}

	maxRetries := w.getGateRetryMax()
	baseDelay := w.getGateRetryBaseDelay()
	waitForBackoff := w.getRetryWaitFunc()

	for retryAttempt := 1; retryAttempt <= maxRetries; retryAttempt++ {
		// Save checkpoint before sleeping so retry state survives restarts.
		w.saveGateRetryCheckpoint(ctx, lease, workspace, passedGates, gateOutput, retryAttempt, plan)

		delay := executor.BackoffDelay(baseDelay, retryAttempt)

		slog.Warn("workflow gate timeout, retrying",
			"task_id", lease.TaskID,
			"gate", gateName,
			"attempt", retryAttempt,
			"max_retries", maxRetries,
			"delay", delay,
			"error", err,
		)

		if pErr := executor.ReportProgress(ctx, w.reporter, lease.LeaseToken, executor.NormalizeProgressPercent(progressPct),
			fmt.Sprintf("Gate %s timeout, retrying (attempt %d/%d, waiting %s)",
				gateName, retryAttempt, maxRetries, delay)); pErr != nil {
			return nil, pErr
		}

		if err := waitForBackoff(ctx, delay); err != nil {
			return nil, err
		}

		result, err = w.gateRunner.RunGates(ctx, []string{gateName}, gateOutput)
		err = dispatch.Finish(ctx, err)
		if err == nil {
			return result, nil
		}
		if errors.As(err, &blocked) {
			return nil, err
		}
		if errors.Is(err, gate.ErrEvaluationBudgetExhausted) || gate.ClassifyEvaluationError(ctx, err) != "evaluation_deadline" {
			return nil, err
		}
	}

	return nil, fmt.Errorf("%w: %w", errWorkflowGateRetryExhausted, err)
}

// beginGateDispatch persists the gate's invocation identity before dispatch,
// using the same checkpoint builder as a gate pass.
func (w *WorkflowRunner) beginGateDispatch(
	ctx context.Context,
	lease *executor.TaskLease,
	workspace *executor.Workspace,
	state, gateName string,
	output gate.StageOutput,
	passedGates []gate.GateResult,
	attempt int,
	plan *gateSequencePlan,
) (context.Context, *executor.GateDispatch, error) {
	if w.completion != nil {
		w.completion.clearGateEvidence(gateName)
	}
	raw := executor.MarshalStageOutputData(lease.TaskID, output.Data)
	if plan.needsBindings() && len(raw) == 0 {
		return ctx, nil, errors.New("cannot serialize configured gate input")
	}
	// Stores without invocation scoping still need the dispute guard durable
	// before the dispute-enabled rerun can dispatch.
	if w.checkpointStore != nil && w.dispute.activeGuard() != nil && !w.dispute.guardPersisted {
		if _, scoped := w.checkpointStore.(executor.InvocationScoper); !scoped {
			if !w.saveWorkflowCheckpoint(ctx, lease, workspace, passedGates, output, attempt, plan) {
				return ctx, nil, &executor.GateInvocationPersistError{GateNames: []string{gateName}}
			}
			w.dispute.guardPersisted = true
		}
	}
	var disputes []executor.GateDispute
	if dispatch := executor.GateDisputeDispatchFromContext(ctx, gateName); dispatch != nil {
		disputes = dispatch.Disputes
	}
	return w.invocations.BeginDispatch(ctx, executor.GateDispatchRequest{
		Store: w.checkpointStore, TaskID: lease.TaskID, RunID: lease.Run.RunID, State: state,
		GateNames: []string{gateName}, Input: raw, Disputes: disputes,
		Save: func(ctx context.Context) bool {
			return w.saveWorkflowCheckpoint(ctx, lease, workspace, passedGates, output, attempt, plan)
		},
	})
}

// dispatchGate runs one gate once under recorded identity, without timeout
// retry: the auto-gate path's existing single-dispatch policy.
func (w *WorkflowRunner) dispatchGate(
	ctx context.Context,
	lease *executor.TaskLease,
	workspace *executor.Workspace,
	state, gateName string,
	output gate.StageOutput,
	passedGates []gate.GateResult,
	attempt int,
	plan *gateSequencePlan,
) (*gate.RunResult, string, error) {
	ctx, dispatch, err := w.beginGateDispatch(ctx, lease, workspace, state, gateName, output, passedGates, attempt, plan)
	if err != nil {
		return nil, "", err
	}
	result, err := w.gateRunner.RunGates(ctx, []string{gateName}, output)
	inv, _ := executor.GateInvocationFromContext(ctx, gateName)
	return result, inv.InvocationID, dispatch.Finish(ctx, err)
}

// handleBlockedGate escalates a held refusal once, never redispatches, and
// retains the checkpoint: its record is what the human resolves against. A
// refusal observed now is an evaluated error outcome and is audited first; a
// block already held before dispatch evaluated nothing and writes no record.
func (w *WorkflowRunner) handleBlockedGate(
	ctx context.Context,
	lease *executor.TaskLease,
	workspace *executor.Workspace,
	state, gateFrom, gateTo string,
	attempt int,
	blocked *executor.GateInvocationBlockedError,
) error {
	if blocked.Cause != nil {
		if err := w.recordWorkflowGateError(ctx, lease, gateFrom, gateTo, blocked.Invocation.GateName, attempt, blocked); err != nil {
			return err
		}
	}
	metadata := buildStateEscalationMetadata(state, "gate", workspace)
	for k, v := range executor.GateInvocationEscalationMetadata(blocked) {
		metadata[k] = v
	}
	event, err := w.buildHumanReviewEvent(ctx, lease, workspace, state, "gate", executor.EscalationReasonGateInvocationBlocked,
		executor.GateInvocationEscalationQuestion(blocked), nil, metadata)
	if err != nil {
		return err
	}
	return w.finalizer.Finalize(ctx, executor.Finalization{
		Payload:          executor.TerminalPayload{Kind: executor.TerminalReportEscalate, Event: event},
		AcceptedResult:   &executor.HandledRunError{Reason: "workflow escalated"},
		RetainCheckpoint: true,
	})
}

// saveGateRetryCheckpoint saves a checkpoint with the gate retry count before
// each retry. It delegates to saveWorkflowCheckpoint so the single checkpoint
// builder (including best-effort workspace dehydration and workspace_uri
// persistence) is shared by both the gate-pass and gate-timeout-retry paths.
func (w *WorkflowRunner) saveGateRetryCheckpoint(
	ctx context.Context,
	lease *executor.TaskLease,
	workspace *executor.Workspace,
	passedGates []gate.GateResult,
	output gate.StageOutput,
	retryCount int,
	plan *gateSequencePlan,
) {
	w.saveWorkflowCheckpoint(ctx, lease, workspace, passedGates, output, retryCount, plan)
}
