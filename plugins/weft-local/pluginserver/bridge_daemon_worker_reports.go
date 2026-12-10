package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// handleGateEvaluation acknowledges only after the local audit transaction commits.
func (b *daemonWorkerBackend) handleGateEvaluation(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	if ctx.Value(workerMutationKey{}) == nil {
		return b.mutateExecution(ctx, params, "gate", (*daemonWorkerBackend).handleGateEvaluation)
	}
	var p daemonproto.WorkerGateEvaluationParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	var bindingErr error
	ctx, bindingErr = b.executionContext(ctx, p.WorkerExecutionBinding, p.Record.TaskID)
	if bindingErr != nil {
		return nil, bindingErr
	}
	if err := fixed.taskSvc.RecordGateEvaluation(ctx, p.Record.TaskID, fixed.workerID, p.Record); err != nil {
		if errors.Is(err, model.ErrInvalid) {
			return nil, workerProtocolError("INVALID_PARAMS", err.Error())
		}
		return nil, workerOwnershipError(ctx, err, p.Record.TaskID)
	}
	return nil, nil
}

// handleAck ensures the claim and admits flat execution at the same fenced
// writer as completion-lock admission. Both use the captured execution ID.
func (b *daemonWorkerBackend) handleAck(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	if ctx.Value(workerMutationKey{}) == nil {
		return b.mutateExecution(ctx, params, "ack", (*daemonWorkerBackend).handleAck)
	}
	var p daemonproto.LeaseTokenParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	var bindingErr error
	var taskID string
	ctx, taskID, bindingErr = b.executionTokenContext(ctx, p.WorkerExecutionBinding, p.LeaseToken)
	if bindingErr != nil {
		return nil, bindingErr
	}
	if err := fixed.leaser.CheckProcessWorkspaceAdmission(ctx, b.store); err != nil {
		return nil, processWorkspaceProtocolRefusal(err)
	}
	current, err := b.getOwnedTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	workerID := fixed.workerID
	taskSvc := fixed.taskSvc
	var claimedFrom model.TaskStatus
	if current == nil || current.ClaimedBy != workerID ||
		(current.Status != model.TaskStatusClaimed && current.Status != model.TaskStatusInProgress) {
		if _, err := taskSvc.Claim(ctx, taskID, workerID); err != nil {
			return nil, workerOwnershipError(ctx, err, taskID)
		}
		if current != nil {
			claimedFrom = current.Status
		}
	}
	if err := taskSvc.BeginPoolDispatchedWork(ctx, taskID, workerID, p.ExecutionID, claimedFrom); err != nil {
		return nil, workerOwnershipError(ctx, err, taskID)
	}
	return nil, nil
}

func (b *daemonWorkerBackend) handleProgress(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	if ctx.Value(workerMutationKey{}) == nil {
		return b.mutateExecution(ctx, params, "progress", (*daemonWorkerBackend).handleProgress)
	}
	var p daemonproto.WorkerProgressParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	var bindingErr error
	var taskID string
	ctx, taskID, bindingErr = b.executionTokenContext(ctx, p.WorkerExecutionBinding, p.LeaseToken)
	if bindingErr != nil {
		return nil, bindingErr
	}
	if err := fixed.reporter.Progress(ctx, taskID, p.Percentage, p.Message); err != nil {
		var mismatch *service.TaskOwnerMismatch
		if errors.As(err, &mismatch) {
			return nil, workerOwnershipError(ctx, err, taskID)
		}
		if ctx.Err() == nil && sqlite.MutationBusyCause(err) {
			return nil, err
		}
		report := fixed.taskSvc.RecordProgressFailure(ctx, taskID, p.Percentage, p.Message, err)
		return nil, retainMutationCause(daemonproto.EncodeProgressReportError(ctx, report), report)
	}
	return nil, nil
}
