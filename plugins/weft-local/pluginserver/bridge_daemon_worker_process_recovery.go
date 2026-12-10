package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func verifyProcessRecoveryHost(ctx context.Context, want daemonproto.ProcessHostIdentity) error {
	return verifyProcessRecoveryHostFrom(ctx, want, procidentity.ProcessHostIdentity)
}

func (b *daemonWorkerBackend) verifyProcessRecoveryHost(ctx context.Context, want daemonproto.ProcessHostIdentity) error {
	if b.captureProcessHost != nil {
		return verifyProcessRecoveryHostFrom(ctx, want, b.captureProcessHost)
	}
	return verifyProcessRecoveryHost(ctx, want)
}

func verifyProcessRecoveryHostFrom(ctx context.Context, want daemonproto.ProcessHostIdentity, capture func(context.Context) (daemonproto.ProcessHostIdentity, error)) error {
	actual, err := capture(ctx)
	if err != nil {
		return retainWorkerProtocolCause(daemonproto.ErrorWithKind("UNAUTHORIZED", "native process origin unavailable", daemonproto.ErrorKindProcessRecoveryOriginCaptureFailed), err)
	}
	if actual.DerivationVersion != want.DerivationVersion {
		return processRecoveryOriginUnverifiable()
	}
	if actual != want {
		return daemonproto.ErrorWithKind("UNAUTHORIZED", "native process origin mismatch", daemonproto.ErrorKindProcessRecoveryOriginMismatch)
	}
	return nil
}
func processRecoveryOriginUnverifiable() error {
	return daemonproto.ErrorWithKind("UNAUTHORIZED", "native process origin unverifiable", daemonproto.ErrorKindProcessRecoveryOriginUnverifiable)
}

func recoveryOperationError(err, errorDuringMutation error, kind string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, storage.ErrProcessRecoveryOriginUnverifiable) {
		return processRecoveryOriginUnverifiable()
	}
	if errors.Is(err, storage.ErrProcessRecoveryOriginMismatch) {
		return daemonproto.ErrorWithKind("UNAUTHORIZED", "native process origin mismatch", daemonproto.ErrorKindProcessRecoveryOriginMismatch)
	}
	if errors.Is(err, storage.ErrProcessHoldConflict) || errors.Is(err, storage.ErrProcessHoldFence) || errors.Is(err, storage.ErrProcessHoldNotFound) {
		return daemonproto.ErrorWithKind("CONFLICT", "process hold or operation fence changed", daemonproto.ErrorKindProcessHoldConflict)
	}
	if errors.Is(err, storage.ErrProcessRecoveryReceiptNotFound) {
		return daemonproto.ErrorWithKind("NOT_FOUND", "process recovery receipt absent", daemonproto.ErrorKindProcessRecoveryReceiptNotFound)
	}
	if errorDuringMutation == nil {
		return daemonproto.Error(daemonproto.CodeInternal, "process recovery commit outcome unknown")
	}
	return daemonproto.ErrorWithKind(daemonproto.CodeInternal, "process recovery rolled back", kind)
}
func (b *daemonWorkerBackend) handleProcessRecord(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeWorkerProcessRecordParams(raw)
	if err != nil {
		return nil, daemonproto.Error(daemonproto.CodeInvalidParams, "invalid process launch record")
	}
	if err = b.verifyProcessRecoveryHost(ctx, p.Host); err != nil {
		return nil, err
	}
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	release, err := acquireExecutionMutation(ctx, b, p.Binding)
	if err != nil {
		return nil, err
	}
	defer release()
	b.mu.Lock()
	capture, known := b.executions[p.Binding.ExecutionID]
	registered := b.registered && b.binding == fixed
	b.mu.Unlock()
	if !registered || known && (!capture.binding.Equal(p.Binding) || capture.workerID != fixed.workerID || capture.root != fixed.acquisitionRoot) {
		return nil, daemonproto.LeaseLossError(executor.LeaseLoss{ExecutionID: p.Binding.ExecutionID, TaskID: p.Binding.TaskID, Lease: p.Binding.Lease, Reason: executor.LeaseLossOwnerMismatch})
	}
	if !known {
		capture = workerExecution{binding: p.Binding, workerID: fixed.workerID, root: fixed.acquisitionRoot}
	}
	ctx = executor.WithLeaseBinding(ctx, capture.binding)
	var result daemonproto.WorkerProcessRecordResult
	var mutationErr error
	err = b.store.WithTx(ctx, func(tx storage.Store) (returned error) {
		defer func() { mutationErr = returned }()
		port, ok := tx.(storage.ProcessRecoveryWriter)
		if !ok {
			return errors.New("native process recovery writer required")
		}
		var e error
		result, e = port.RecordProcessLaunch(ctx, p, capture.rowID, capture.workerID, capture.root, time.Now().UTC())
		return e
	})
	if errors.Is(err, storage.ErrProcessHoldFence) {
		return nil, daemonproto.LeaseLossError(executor.LeaseLoss{ExecutionID: p.Binding.ExecutionID, TaskID: p.Binding.TaskID, Lease: p.Binding.Lease, Reason: executor.LeaseLossRenewalRefused})
	}
	if err != nil {
		return nil, recoveryOperationError(err, mutationErr, daemonproto.ErrorKindProcessRecordFailed)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if _, err = daemonproto.DecodeWorkerProcessRecordResult(encoded); err != nil {
		return nil, daemonproto.Error(daemonproto.CodeInternal, "invalid process record receipt")
	}
	return encoded, nil
}
func (b *daemonWorkerBackend) handleProcessRecoveryApply(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeWorkerProcessRecoveryApplyParams(raw)
	if err != nil {
		return nil, daemonproto.Error(daemonproto.CodeInvalidParams, "invalid process recovery intent")
	}
	actor, authorized := localOperatorPrincipal()
	if !authorized {
		return nil, daemonproto.ErrorWithKind("UNAUTHORIZED", "operator process credentials required", daemonproto.ErrorKindProcessHoldOperatorRequired)
	}
	if err = b.verifyProcessRecoveryHost(ctx, p.Host); err != nil {
		return nil, err
	}
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	binding := b.requestBinding(ctx)
	var result daemonproto.WorkerProcessRecoveryApplyResult
	var mutationErr error
	err = b.store.WithTx(ctx, func(tx storage.Store) (returned error) {
		defer func() { mutationErr = returned }()
		port, ok := tx.(storage.ProcessRecoveryWriter)
		if !ok {
			return errors.New("native process recovery writer required")
		}
		var e error
		result, e = port.ApplyProcessRecovery(ctx, p, actor, time.Now, func(ctx context.Context, tx storage.Store, task, owner string) error {
			_, e := binding.taskSvc.InTransaction(tx).ReleaseAudited(ctx, task, owner, "proven process census operation="+p.OperationID)
			return e
		})
		return e
	})
	if err != nil {
		return nil, recoveryOperationError(err, mutationErr, daemonproto.ErrorKindProcessRecoveryApplyFailed)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, daemonproto.Error(daemonproto.CodeInternal, "cannot encode process recovery receipt")
	}
	if _, err = daemonproto.DecodeWorkerProcessRecoveryApplyResult(encoded); err != nil {
		return nil, daemonproto.Error(daemonproto.CodeInternal, "invalid process recovery receipt")
	}
	return encoded, nil
}
