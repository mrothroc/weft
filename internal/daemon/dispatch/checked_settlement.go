package dispatch

import (
	"context"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

type boundSettlementBackend struct {
	backend  daemonproto.DispatchSettlementBackend
	validate func(string) error
}

func NewBoundSettlementBackend(b daemonproto.DispatchSettlementBackend, validate func(string) error) daemonproto.DispatchSettlementBackend {
	return &boundSettlementBackend{b, validate}
}
func settlementCall[P, R any](ctx context.Context, b *boundSettlementBackend, method string, p P, call func(context.Context, P) (R, error)) (R, error) {
	return checkedContractCall(ctx, b.validate, method, p, call, daemonproto.DecodeDispatchSettlementRequest, daemonproto.DecodeDispatchSettlementResponse)
}
func (b *boundSettlementBackend) Contract(ctx context.Context) (daemonproto.DispatchSettlementContractResult, error) {
	return settlementCall(ctx, b, daemonproto.MethodDispatchSettlementContract, daemonproto.DispatchLifecycleContractParams{Version: 1}, func(ctx context.Context, _ daemonproto.DispatchLifecycleContractParams) (daemonproto.DispatchSettlementContractResult, error) {
		return b.backend.Contract(ctx)
	})
}
func (b *boundSettlementBackend) ListPending(ctx context.Context, p daemonproto.DispatchSettlementPendingParams) (daemonproto.DispatchSettlementPendingResult, error) {
	return settlementCall(ctx, b, daemonproto.MethodEscalationListPending, p, b.backend.ListPending)
}
func (b *boundSettlementBackend) Read(ctx context.Context, p daemonproto.DispatchLifecycleReadParams) (daemonproto.DispatchSettlementReadResult, error) {
	return settlementCall(ctx, b, daemonproto.MethodDispatchSettlementRead, p, b.backend.Read)
}
func (b *boundSettlementBackend) Apply(ctx context.Context, p daemonproto.DispatchSettlementApplyParams) (daemonproto.DispatchSettlementApplyResult, error) {
	return settlementCall(ctx, b, daemonproto.MethodDispatchSettlementApply, p, b.backend.Apply)
}
