package app

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func (e *guardedDaemonEnqueuer) LifecycleBackend(ctx context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	if err := e.check("enqueue lifecycle backend"); err != nil {
		return nil, err
	}
	port, ok := e.enqueuer.(dispatch.GuardedProvider)
	if !ok {
		return nil, dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), "guarded provider", nil)
	}
	backend, err := port.LifecycleBackend(ctx)
	if err != nil {
		return nil, dispatch.SafeLifecycleDiagnostic(err)
	}
	if backend == nil {
		return nil, dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), "lifecycle backend", nil)
	}
	return dispatch.NewBoundLifecycleBackend(backend, e.check), nil
}
func (e *guardedDaemonEnqueuer) SubmitGuarded(ctx context.Context, params hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	if err := e.check("guarded enqueue"); err != nil {
		return hostproto.EnqueueResult{}, err
	}
	port, ok := e.enqueuer.(dispatch.GuardedProvider)
	if !ok {
		return hostproto.EnqueueResult{}, dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), "guarded provider", nil)
	}
	return port.SubmitGuarded(ctx, params)
}

func (e *guardedDaemonEnqueuer) CheckPoolAdmission(ctx context.Context, params daemonproto.PoolAdmissionCheckParams) (string, error) {
	if err := e.check("pool admission check"); err != nil {
		return "", err
	}
	port, ok := e.enqueuer.(dispatch.PoolAdmissionChecker)
	if !ok {
		return "", nil
	}
	return port.CheckPoolAdmission(ctx, params)
}

var _ dispatch.GuardedProvider = (*guardedDaemonEnqueuer)(nil)
var _ dispatch.PoolAdmissionChecker = (*guardedDaemonEnqueuer)(nil)

func (e *guardedDaemonEnqueuer) TransferSchedulerDispatch(ctx context.Context, params daemonproto.SchedulerDispatchTransferParams) (daemonproto.SchedulerDispatchTransferResult, error) {
	if err := e.check("scheduler dispatch transfer"); err != nil {
		return daemonproto.SchedulerDispatchTransferResult{}, err
	}
	port, ok := e.enqueuer.(dispatch.SchedulerDispatchTransferer)
	if !ok {
		return daemonproto.SchedulerDispatchTransferResult{}, dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), "scheduler transfer", nil)
	}
	return port.TransferSchedulerDispatch(ctx, params)
}

func (e *guardedDaemonEnqueuer) SchedulerDispatchContract(ctx context.Context) (daemonproto.SchedulerDispatchContractResult, error) {
	if err := e.check("scheduler SchedulerDispatchContract"); err != nil {
		return daemonproto.SchedulerDispatchContractResult{}, err
	}
	port, ok := e.enqueuer.(dispatch.SchedulerBackend)
	if !ok {
		return daemonproto.SchedulerDispatchContractResult{}, dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), "scheduler SchedulerDispatchContract", nil)
	}
	return port.SchedulerDispatchContract(ctx)
}

func (e *guardedDaemonEnqueuer) AcquireSchedulerLease(ctx context.Context, params daemonproto.SchedulerLeaseParams) (daemonproto.SchedulerLeaseResult, error) {
	if err := e.check("scheduler AcquireSchedulerLease"); err != nil {
		return daemonproto.SchedulerLeaseResult{}, err
	}
	port, ok := e.enqueuer.(dispatch.SchedulerBackend)
	if !ok {
		return daemonproto.SchedulerLeaseResult{}, dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), "scheduler AcquireSchedulerLease", nil)
	}
	return port.AcquireSchedulerLease(ctx, params)
}

func (e *guardedDaemonEnqueuer) ReconcileSchedulerDispatch(ctx context.Context, params daemonproto.SchedulerDispatchReconcileParams) (daemonproto.SchedulerDispatchReconcileResult, error) {
	if err := e.check("scheduler ReconcileSchedulerDispatch"); err != nil {
		return daemonproto.SchedulerDispatchReconcileResult{}, err
	}
	port, ok := e.enqueuer.(dispatch.SchedulerBackend)
	if !ok {
		return daemonproto.SchedulerDispatchReconcileResult{}, dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), "scheduler ReconcileSchedulerDispatch", nil)
	}
	return port.ReconcileSchedulerDispatch(ctx, params)
}

func (e *guardedDaemonEnqueuer) CancelSchedulerDispatch(ctx context.Context, params daemonproto.SchedulerDispatchCancelParams) (daemonproto.SchedulerDispatchCancelResult, error) {
	if err := e.check("scheduler CancelSchedulerDispatch"); err != nil {
		return daemonproto.SchedulerDispatchCancelResult{}, err
	}
	port, ok := e.enqueuer.(dispatch.SchedulerBackend)
	if !ok {
		return daemonproto.SchedulerDispatchCancelResult{}, dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), "scheduler CancelSchedulerDispatch", nil)
	}
	return port.CancelSchedulerDispatch(ctx, params)
}

func (e *guardedDaemonEnqueuer) NackSchedulerAcquisition(ctx context.Context, params daemonproto.SchedulerNackParams) (daemonproto.SchedulerAcquisitionAckResult, error) {
	if err := e.check("scheduler NackSchedulerAcquisition"); err != nil {
		return daemonproto.SchedulerAcquisitionAckResult{}, err
	}
	port, ok := e.enqueuer.(dispatch.SchedulerBackend)
	if !ok {
		return daemonproto.SchedulerAcquisitionAckResult{}, dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), "scheduler NackSchedulerAcquisition", nil)
	}
	return port.NackSchedulerAcquisition(ctx, params)
}

func (e *guardedDaemonEnqueuer) ExtendSchedulerAcquisition(ctx context.Context, params daemonproto.SchedulerExtendParams) (daemonproto.SchedulerExtendResult, error) {
	if err := e.check("scheduler ExtendSchedulerAcquisition"); err != nil {
		return daemonproto.SchedulerExtendResult{}, err
	}
	port, ok := e.enqueuer.(dispatch.SchedulerBackend)
	if !ok {
		return daemonproto.SchedulerExtendResult{}, dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), "scheduler ExtendSchedulerAcquisition", nil)
	}
	return port.ExtendSchedulerAcquisition(ctx, params)
}

var _ dispatch.PoolOptionsResolver = (*guardedDaemonEnqueuer)(nil)

func (e *guardedDaemonEnqueuer) DeclaresPoolOptions() bool {
	port, ok := e.enqueuer.(dispatch.PoolOptionsResolver)
	return ok && port.DeclaresPoolOptions()
}
func (e *guardedDaemonEnqueuer) ResolvePoolOptions(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if err := e.check("resolve pool options"); err != nil {
		return nil, err
	}
	port, ok := e.enqueuer.(dispatch.PoolOptionsResolver)
	if !ok {
		return nil, dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), "resolve pool options", nil)
	}
	return port.ResolvePoolOptions(ctx, raw)
}
