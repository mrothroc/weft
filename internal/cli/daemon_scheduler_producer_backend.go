package cli

import (
	"context"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

var _ dispatch.SchedulerBackend = (*pluginSchedulerBackend)(nil)

func (b *pluginSchedulerBackend) SchedulerDispatchContract(ctx context.Context) (out daemonproto.SchedulerDispatchContractResult, err error) {
	err = b.route(ctx, daemonproto.MethodSchedulerDispatchContract, daemonproto.DispatchLifecycleContractParams{Version: 1}, &out)
	return
}
func (b *pluginSchedulerBackend) AcquireSchedulerLease(ctx context.Context, p daemonproto.SchedulerLeaseParams) (out daemonproto.SchedulerLeaseResult, err error) {
	err = b.route(ctx, daemonproto.MethodSchedulerLease, p, &out)
	return
}
func (b *pluginSchedulerBackend) ReconcileSchedulerDispatch(ctx context.Context, p daemonproto.SchedulerDispatchReconcileParams) (out daemonproto.SchedulerDispatchReconcileResult, err error) {
	err = b.route(ctx, daemonproto.MethodSchedulerDispatchReconcile, p, &out)
	return
}
func (b *pluginSchedulerBackend) CancelSchedulerDispatch(ctx context.Context, p daemonproto.SchedulerDispatchCancelParams) (out daemonproto.SchedulerDispatchCancelResult, err error) {
	err = b.route(ctx, daemonproto.MethodSchedulerDispatchCancel, p, &out)
	return
}
func (b *pluginSchedulerBackend) NackSchedulerAcquisition(ctx context.Context, p daemonproto.SchedulerNackParams) (out daemonproto.SchedulerAcquisitionAckResult, err error) {
	err = b.route(ctx, daemonproto.MethodSchedulerNack, p, &out)
	return
}
func (b *pluginSchedulerBackend) ExtendSchedulerAcquisition(ctx context.Context, p daemonproto.SchedulerExtendParams) (out daemonproto.SchedulerExtendResult, err error) {
	err = b.route(ctx, daemonproto.MethodSchedulerExtend, p, &out)
	return
}
