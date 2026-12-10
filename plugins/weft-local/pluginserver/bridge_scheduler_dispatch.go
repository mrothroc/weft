package pluginserver

import (
	"context"
	"encoding/json"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (b *daemonSchedulerBackend) handleSchedulerDispatchTransfer(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeSchedulerDispatchTransferParams(raw)
	if err != nil {
		return nil, err
	}
	port, ok := b.store.(storage.SchedulerDispatchStore)
	if !ok {
		return nil, lifecycleBridgeUnavailable()
	}

	result, err := port.TransferSchedulerDispatch(ctx, p, time.Now, func(tx storage.Store) error {
		_, e := b.taskSvc.InTransaction(tx).ReleaseAudited(ctx, p.Source.TaskID, schedulerAgentID, "selection transferred to dispatch")
		return e
	})
	if err != nil {
		return nil, lifecycleBridgeError(err)
	}
	return schedulerResult(daemonproto.MethodSchedulerDispatchTransfer, p, result)
}

func (b *daemonSchedulerBackend) handleSchedulerDispatchReconcile(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeSchedulerDispatchReconcileParams(raw)
	if err != nil {
		return nil, err
	}
	port, ok := b.store.(storage.SchedulerDispatchStore)
	if !ok {
		return nil, lifecycleBridgeUnavailable()
	}
	if p.Policy != nil {
		return b.readSchedulerPolicy(ctx, p)
	}
	if err = b.recoverExpiredSchedulerSelections(ctx, p); err != nil {
		return nil, lifecycleBridgeError(err)
	}
	result, err := port.ReconcileSchedulerDispatch(ctx, p, time.Now, b.releaseSchedulerPoolTask)
	if err != nil {
		return nil, lifecycleBridgeError(err)
	}
	return schedulerResult(daemonproto.MethodSchedulerDispatchReconcile, p, result)
}

func (b *daemonSchedulerBackend) handleSchedulerDispatchCancel(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeSchedulerDispatchCancelParams(raw)
	if err != nil {
		return nil, err
	}
	port, ok := b.store.(storage.SchedulerDispatchStore)
	if !ok {
		return nil, lifecycleBridgeUnavailable()
	}
	result, err := port.CancelSchedulerDispatch(ctx, p, time.Now, func(tx storage.Store) error {
		_, e := b.taskSvc.InTransaction(tx).TransitionTaskAndClearClaim(ctx, p.Origin.WorkKey, service.TaskClearClaimCommand{Status: model.TaskStatusCancelled, Reason: "daemon cancelled exact scheduler occurrence", Force: true, ChangedBy: schedulerAgentID})
		return e
	})
	if err != nil {
		return nil, lifecycleBridgeError(err)
	}
	return schedulerResult(daemonproto.MethodSchedulerDispatchCancel, p, result)
}

func (b *daemonSchedulerBackend) releaseSchedulerPoolTask(ctx context.Context, tx storage.Store, task, owner string) error {
	_, err := b.taskSvc.InTransaction(tx).ReleaseAudited(ctx, task, owner, "expired scheduler worker grant recovered")
	return err
}

func (b *daemonSchedulerBackend) handleSchedulerDispatchContract(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeDispatchLifecycleContractParams(raw)
	if err != nil {
		return nil, err
	}
	port, ok := b.store.(storage.SchedulerDispatchStore)
	if !ok {
		return nil, lifecycleBridgeUnavailable()
	}
	result, err := port.SchedulerDispatchContract(ctx)
	if err != nil {
		return nil, lifecycleBridgeError(err)
	}
	return schedulerResult(daemonproto.MethodSchedulerDispatchContract, p, result)
}
func (b *daemonSchedulerBackend) recoverExpiredSchedulerSelections(ctx context.Context, p daemonproto.SchedulerDispatchReconcileParams) error {
	port, ok := b.store.(storage.SchedulerLifecycleStore)
	if !ok {
		return lifecycleBridgeUnavailable()
	}
	contract, err := port.SchedulerLifecycleContract(ctx)
	if err != nil {
		return err
	}
	if contract.ProviderNamespace != p.ProviderNamespace {
		return daemonproto.ErrorWithKind("CONFLICT", "scheduler provider namespace changed", daemonproto.ErrorKindLifecycleNamespace)
	}
	candidates, err := port.SchedulerRecoveryCandidates(ctx, time.Now().UTC())
	if err != nil {
		return err
	}
	for _, source := range candidates {
		if source.RepoRoot != p.RepoRoot {
			continue
		}
		if _, err = port.UpdateSchedulerAcquisition(ctx, source, "recover", 0, time.Now, func(tx storage.Store) error {
			current, e := tx.GetTask(ctx, source.TaskID)
			if e != nil {
				return e
			}
			if current.ClaimedBy == "" {
				return nil
			}
			_, e = b.taskSvc.InTransaction(tx).ReleaseAudited(ctx, source.TaskID, schedulerAgentID, "expired scheduler selection recovered")
			return e
		}); err != nil {
			return err
		}
	}
	return nil
}
