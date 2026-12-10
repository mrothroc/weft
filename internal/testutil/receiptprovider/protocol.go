package receiptprovider

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

// Invoke is the parameter-level adapter for protocol-client fixtures. Transport
// framing stays in core/plugin/transport; all lifecycle DTOs use daemonproto.
func (p *Provider) Invoke(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	switch method {
	case hostproto.MethodRunContract:
		return json.Marshal(hostproto.RunContractResult{Version: 1, PoolAdmission: true, RunBinding: true, PoolAdmissionDedup: hostproto.PoolAdmissionDedupContract, DedupNamespaceID: p.Namespace})
	case daemonproto.MethodDispatchSettlementContract, daemonproto.MethodDispatchSettlementRead, daemonproto.MethodDispatchSettlementApply, daemonproto.MethodEscalationListPending:
		return p.invokeSettlement(ctx, method, raw)
	case daemonproto.MethodDispatchLifecycleContract:
		return call(ctx, raw, daemonproto.DecodeDispatchLifecycleContractParams, func(ctx context.Context, _ daemonproto.DispatchLifecycleContractParams) (daemonproto.DispatchLifecycleContractResult, error) {
			return p.Contract(ctx)
		})
	case daemonproto.MethodDispatchLifecycleOpen:
		return call(ctx, raw, daemonproto.DecodeDispatchLifecycleOpenParams, p.Open)
	case daemonproto.MethodDispatchLifecycleRead:
		return call(ctx, raw, daemonproto.DecodeDispatchLifecycleReadParams, p.Read)
	case daemonproto.MethodDispatchLifecycleApply:
		return call(ctx, raw, daemonproto.DecodeDispatchLifecycleApplyParams, p.Apply)
	case daemonproto.MethodWorkSessionReserve:
		return call(ctx, raw, daemonproto.DecodeWorkSessionReserveParams, p.Reserve)
	case daemonproto.MethodWorkSessionRelease:
		return call(ctx, raw, daemonproto.DecodeWorkSessionReleaseParams, p.Release)
	case hostproto.MethodEnqueue:
		return call(ctx, raw, hostproto.DecodeGuardedEnqueueParams, p.SubmitGuarded)
	default:
		return nil, daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "fixture requires guarded lifecycle methods", daemonproto.ErrorKindLifecycleRequired)
	}
}
func call[P, R any](ctx context.Context, raw json.RawMessage, decode func(json.RawMessage) (P, error), effect func(context.Context, P) (R, error)) (json.RawMessage, error) {
	params, err := decode(raw)
	if err != nil {
		return nil, err
	}
	result, err := effect(ctx, params)
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}
