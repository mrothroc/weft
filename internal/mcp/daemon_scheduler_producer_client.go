package mcp

import (
	"context"
	"encoding/json"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

var _ dispatch.SchedulerBackend = (*ProtocolEnqueuer)(nil)

func (e *ProtocolEnqueuer) schedulerCall(ctx context.Context, method string, p any) (any, error) {
	if e == nil || e.invoke == nil {
		return nil, dispatch.NewProviderLifecycleUnavailable("selected daemon provider", method, nil)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	request, err := daemonproto.DecodeSchedulerLifecycleRequest(method, raw)
	if err != nil {
		return nil, err
	}
	raw, err = e.invoke(ctx, method, raw)
	if err != nil {
		return nil, dispatch.SafeLifecycleDiagnostic(err)
	}
	return daemonproto.DecodeSchedulerLifecycleResponse(method, request, raw)
}
func (e *ProtocolEnqueuer) SchedulerDispatchContract(ctx context.Context) (out daemonproto.SchedulerDispatchContractResult, err error) {
	value, err := e.schedulerCall(ctx, daemonproto.MethodSchedulerDispatchContract, daemonproto.DispatchLifecycleContractParams{Version: 1})
	if err != nil {
		return out, err
	}
	return value.(daemonproto.SchedulerDispatchContractResult), nil
}
func (e *ProtocolEnqueuer) AcquireSchedulerLease(ctx context.Context, p daemonproto.SchedulerLeaseParams) (out daemonproto.SchedulerLeaseResult, err error) {
	value, err := e.schedulerCall(ctx, daemonproto.MethodSchedulerLease, p)
	if err != nil {
		return out, err
	}
	return value.(daemonproto.SchedulerLeaseResult), nil
}
func (e *ProtocolEnqueuer) ReconcileSchedulerDispatch(ctx context.Context, p daemonproto.SchedulerDispatchReconcileParams) (out daemonproto.SchedulerDispatchReconcileResult, err error) {
	value, err := e.schedulerCall(ctx, daemonproto.MethodSchedulerDispatchReconcile, p)
	if err != nil {
		return out, err
	}
	return value.(daemonproto.SchedulerDispatchReconcileResult), nil
}
func (e *ProtocolEnqueuer) CancelSchedulerDispatch(ctx context.Context, p daemonproto.SchedulerDispatchCancelParams) (out daemonproto.SchedulerDispatchCancelResult, err error) {
	value, err := e.schedulerCall(ctx, daemonproto.MethodSchedulerDispatchCancel, p)
	if err != nil {
		return out, err
	}
	return value.(daemonproto.SchedulerDispatchCancelResult), nil
}
func (e *ProtocolEnqueuer) NackSchedulerAcquisition(ctx context.Context, p daemonproto.SchedulerNackParams) (out daemonproto.SchedulerAcquisitionAckResult, err error) {
	value, err := e.schedulerCall(ctx, daemonproto.MethodSchedulerNack, p)
	if err != nil {
		return out, err
	}
	return value.(daemonproto.SchedulerAcquisitionAckResult), nil
}
func (e *ProtocolEnqueuer) ExtendSchedulerAcquisition(ctx context.Context, p daemonproto.SchedulerExtendParams) (out daemonproto.SchedulerExtendResult, err error) {
	value, err := e.schedulerCall(ctx, daemonproto.MethodSchedulerExtend, p)
	if err != nil {
		return out, err
	}
	return value.(daemonproto.SchedulerExtendResult), nil
}
