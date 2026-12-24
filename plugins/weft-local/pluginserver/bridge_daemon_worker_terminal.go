package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// handleComplete and handleFail share atomic terminal bookkeeping. Operation
// receipts are authenticated by mutateExecution before idempotent redelivery.
func (b *daemonWorkerBackend) handleComplete(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	if ctx.Value(workerMutationKey{}) == nil {
		return b.mutateExecution(ctx, params, "complete", (*daemonWorkerBackend).handleComplete)
	}
	var p daemonproto.WorkerCompleteParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	return b.reportTerminal(ctx, p.WorkerExecutionBinding, p.LeaseToken, "completed", false, func(ctx context.Context, taskID string) error {
		return fixed.reporter.Complete(ctx, taskID, p.Result)
	})
}

func (b *daemonWorkerBackend) handleFail(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	if ctx.Value(workerMutationKey{}) == nil {
		return b.mutateExecution(ctx, params, "fail", (*daemonWorkerBackend).handleFail)
	}
	p, decodeErr := daemonproto.DecodeWorkerFailParams(params)
	if decodeErr != nil {
		return nil, decodeErr
	}
	ctx, err := b.retainTerminalProcessDrain(ctx, p.ExecutionID, p.ProcessDrain)
	if err != nil {
		return nil, err
	}
	problem, isReport := executor.EnvironmentProblemFromReason(p.Reason)
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if isReport && (!b.scoped || !ok || p.Run == nil || !binding.Run.Equal(*p.Run) || binding.ExecutionID != p.ExecutionID) {
		return nil, workerProtocolError("INVALID_PARAMS", "environment report binding mismatch")
	}
	return b.reportTerminal(ctx, p.WorkerExecutionBinding, p.LeaseToken, "failed", isReport, func(ctx context.Context, taskID string) error {
		if err := fixed.reporter.Fail(ctx, taskID, p.Reason); err != nil || !isReport {
			return err
		}
		digest, _ := ctx.Value(processHoldDigestKey{}).(string)
		return sqlite.RecordEnvironmentProblem(ctx, b.store, sqlite.EnvironmentTerminal{
			Source: "worker", Root: fixed.root, TaskID: taskID, RunID: binding.Run.RunID, Attempt: binding.Run.Attempt,
			ExecutionID: binding.ExecutionID, Generation: binding.Lease.Generation, Operation: digest,
		}, problem, time.Now())
	})
}

func (b *daemonWorkerBackend) reportTerminal(ctx context.Context, binding daemonproto.WorkerExecutionBinding, token, status string, requireChange bool, report func(context.Context, string) error) (json.RawMessage, error) {
	commitCtx, cancel := detachedTerminalContext(ctx)
	defer cancel()
	commitCtx, taskID, err := b.executionTokenContext(commitCtx, binding, token)
	if err != nil {
		return nil, err
	}
	if err = b.checkTaskOwner(commitCtx, taskID); err != nil {
		return nil, err
	}
	already, err := b.alreadyTerminal(commitCtx, taskID)
	if err != nil {
		return nil, workerOwnershipError(commitCtx, err, taskID)
	}
	if already && requireChange {
		return nil, errors.New("environment report requires a new terminal")
	}
	if !already {
		if err = report(commitCtx, taskID); err != nil && (requireChange || !isWorkerTerminalNoop(err)) {
			return nil, workerOwnershipError(commitCtx, err, taskID)
		}
	}
	if err = b.sweepQueue(commitCtx, token, status); err != nil {
		return nil, retainMutationCause(workerProtocolError("INTERNAL", fmt.Sprintf("terminal queue write failed: %v", err)), err)
	}
	if err := b.releaseTerminalLock(commitCtx, binding.ExecutionID, taskID); err != nil {
		return nil, err
	}
	b.settleExecution(commitCtx)
	return nil, nil
}

func (b *daemonWorkerBackend) handleEscalate(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	if ctx.Value(workerMutationKey{}) == nil {
		return b.mutateExecution(ctx, params, "escalate", (*daemonWorkerBackend).handleEscalate)
	}
	p, decodeErr := daemonproto.DecodeWorkerEscalateParams(params)
	if decodeErr != nil {
		return nil, decodeErr
	}
	receivedCtx, receivedCancel := detachedTerminalContext(ctx)
	defer receivedCancel()
	ctx = receivedCtx
	var bindingErr error
	var taskID string
	ctx, taskID, bindingErr = b.executionTokenContext(ctx, p.WorkerExecutionBinding, p.LeaseToken)
	if bindingErr != nil {
		return nil, bindingErr
	}
	ctx, bindingErr = b.retainTerminalProcessDrain(ctx, p.ExecutionID, p.ProcessDrain)
	if bindingErr != nil {
		return nil, bindingErr
	}
	// A received terminal report must commit even if the RPC is cancelled: the
	// task-side escalation write (task status + escalations row + claim release)
	// and the queue sweep all run on the detached ctx.
	if err := b.checkTaskOwner(ctx, taskID); err != nil {
		return nil, err
	}
	commitCtx, cancel := detachedTerminalContext(ctx)
	defer cancel()
	// The sweep is deliberately NOT downstream of the escalation result. If the
	// escalation audit write is what failed, gating the sweep on it would leave
	// the row leased forever — the precise defect this handler used to have.
	// "failed" is the queue row's existing "lease ended without success" value
	// (the same call handleFail makes); the authoritative escalation disposition
	// lives in the escalations table, not in the queue row. See
	// KB ca1f3643-22dd-4d93-8e9c-5afa63c4ae76.
	binding, _ := executor.LeaseBindingFromContext(ctx)
	if binding.Run.RunID != "" {
		metadata := make(map[string]string, len(p.Event.Metadata)+1)
		for key, value := range p.Event.Metadata {
			metadata[key] = value
		}
		metadata["run_id"] = binding.Run.RunID
		p.Event.Metadata = metadata
	}
	reporter, evt, err := b.escalationReporterFor(fixed, taskID, p.Event)
	if err != nil {
		return nil, workerOwnershipError(ctx, err, taskID)
	}
	err = reporter.Escalate(commitCtx, taskID, evt)
	if sweepErr := b.sweepQueue(commitCtx, p.LeaseToken, "failed"); sweepErr != nil {
		return nil, retainMutationCause(workerProtocolError("INTERNAL", fmt.Sprintf("terminal queue write failed: %v", sweepErr)), errors.Join(err, sweepErr))
	}
	if err != nil {
		return nil, workerOwnershipError(ctx, err, taskID)
	}
	if err := b.releaseTerminalLock(commitCtx, p.ExecutionID, taskID); err != nil {
		return nil, err
	}
	b.settleExecution(ctx)
	return nil, nil
}

// alreadyTerminal reports whether the task already reached a terminal status,
// so a re-delivered complete/fail can short-circuit to success.
func (b *daemonWorkerBackend) alreadyTerminal(ctx context.Context, taskID string) (bool, error) {
	fixed := b.requestBinding(ctx)
	current, err := fixed.taskSvc.Get(ctx, taskID)
	if err != nil {
		return false, err
	}
	return current.Status == model.TaskStatusCompleted ||
		current.Status == model.TaskStatusCancelled, nil
}

// sweepQueue joins the guarded terminal transaction. A real queue write failure
// must roll back the task outcome; an already-terminal row is an idempotent no-op.
func (b *daemonWorkerBackend) sweepQueue(ctx context.Context, leaseToken, status string) error {
	fixed := b.requestBinding(ctx)
	if err := fixed.leaser.UpdateStatus(ctx, leaseToken, status); err != nil {
		if errors.Is(err, sqlite.ErrQueueLeaseNotFound) || errors.Is(err, sqlite.ErrQueueLeaseExpired) {
			return nil
		}
		return err
	}
	return nil
}

// isWorkerTerminalNoop reports whether an error from the reporter/queue should
// be treated as an idempotent success (the work already reached a terminal
// state on a prior delivery).
func isWorkerTerminalNoop(err error) bool {
	return errors.Is(err, sqlite.ErrQueueLeaseNotFound) ||
		errors.Is(err, sqlite.ErrQueueLeaseExpired) ||
		errors.Is(err, executor.ErrLeaseNotFound) ||
		errors.Is(err, executor.ErrLeaseExpired)
}

// releaseTerminalLock shares the terminal transaction and its acquisition guard.
func (b *daemonWorkerBackend) releaseTerminalLock(ctx context.Context, executionID, taskID string) error {
	if held, _ := ctx.Value(processHoldRetainedKey{}).(bool); held {
		return nil
	}
	b.mu.Lock()
	capture, known := b.executions[executionID]
	b.mu.Unlock()
	if !known {
		return nil
	}
	want, err := sqlite.CompletionLockFor(taskID, capture.workerID, capture.root, capture.storageRef)
	if err != nil {
		return retainMutationCause(mapLockStoreError(err), err)
	}
	if err := sqlite.ClearCompletionLock(ctx, b.store, want, capture.lockHeld, true); err != nil {
		refusal := completionLockError(ctx, b.store, err)
		var legacy *sqlite.LegacyCompletionLockError
		if errors.As(err, &legacy) && legacy != nil {
			slog.WarnContext(ctx, "legacy completion lock refused terminal report", "task_id", taskID, "holder", legacy.Holder, "refusal", refusal.Error())
		}
		return retainMutationCause(refusal, err)
	}
	if !capture.lockHeld {
		return nil
	}

	capture.lockHeld = false
	b.mu.Lock()
	b.executions[executionID] = capture
	b.mu.Unlock()
	return nil
}
