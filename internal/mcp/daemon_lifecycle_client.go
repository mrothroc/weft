package mcp

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/plugin"
)

// ProtocolLifecycleBackend uses the existing daemon invoke/framing path. Every
// new lifecycle call installs the shared private policy before invoking it.
type ProtocolLifecycleBackend struct{ invoke DaemonInvoke }

func NewProtocolLifecycleBackend(invoke DaemonInvoke) *ProtocolLifecycleBackend {
	return &ProtocolLifecycleBackend{invoke: invoke}
}

func callLifecycle[T any](ctx context.Context, invoke DaemonInvoke, method string, params any) (out T, err error) {
	return callDaemonContract[T](ctx, invoke, method, params, daemonproto.DecodeDispatchLifecycleRequest, daemonproto.DecodeDispatchLifecycleResponse)
}
func callDaemonContract[T any](ctx context.Context, invoke DaemonInvoke, method string, params any, decodeRequest func(string, json.RawMessage) (any, error), decodeResponse func(any, json.RawMessage) (any, error)) (out T, err error) {
	if invoke == nil {
		return out, errors.New("provider lifecycle invoke unavailable")
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return out, errors.New("provider lifecycle request unavailable")
	}
	request, err := decodeRequest(method, raw)
	if err != nil {
		return out, err
	}
	raw, err = invoke(plugin.WithPrivateDiagnostics(ctx), method, raw)
	if err != nil {
		return out, dispatch.SafeLifecycleDiagnostic(err)
	}
	result, err := decodeResponse(request, raw)
	if err != nil {
		return out, err
	}
	out, ok := result.(T)
	if !ok {
		return out, errors.New("provider lifecycle result type unavailable")
	}
	return out, nil
}
func (p *ProtocolLifecycleBackend) Contract(ctx context.Context) (daemonproto.DispatchLifecycleContractResult, error) {
	return callLifecycle[daemonproto.DispatchLifecycleContractResult](ctx, p.invoke, daemonproto.MethodDispatchLifecycleContract, daemonproto.DispatchLifecycleContractParams{Version: daemonproto.DispatchLifecycleVersion})
}
func (p *ProtocolLifecycleBackend) Open(ctx context.Context, params daemonproto.DispatchLifecycleOpenParams) (daemonproto.DispatchLifecycleOpenResult, error) {
	return callLifecycle[daemonproto.DispatchLifecycleOpenResult](ctx, p.invoke, daemonproto.MethodDispatchLifecycleOpen, params)
}
func (p *ProtocolLifecycleBackend) Read(ctx context.Context, params daemonproto.DispatchLifecycleReadParams) (daemonproto.DispatchLifecycleReadResult, error) {
	return callLifecycle[daemonproto.DispatchLifecycleReadResult](ctx, p.invoke, daemonproto.MethodDispatchLifecycleRead, params)
}
func (p *ProtocolLifecycleBackend) Apply(ctx context.Context, params daemonproto.DispatchLifecycleApplyParams) (daemonproto.DispatchLifecycleApplyResult, error) {
	return callLifecycle[daemonproto.DispatchLifecycleApplyResult](ctx, p.invoke, daemonproto.MethodDispatchLifecycleApply, params)
}
func (p *ProtocolLifecycleBackend) Reserve(ctx context.Context, params daemonproto.WorkSessionReserveParams) (daemonproto.WorkSessionReserveResult, error) {
	return callLifecycle[daemonproto.WorkSessionReserveResult](ctx, p.invoke, daemonproto.MethodWorkSessionReserve, params)
}
func (p *ProtocolLifecycleBackend) Release(ctx context.Context, params daemonproto.WorkSessionReleaseParams) (daemonproto.WorkSessionReleaseResult, error) {
	return callLifecycle[daemonproto.WorkSessionReleaseResult](ctx, p.invoke, daemonproto.MethodWorkSessionRelease, params)
}

var _ daemonproto.DispatchLifecycleBackend = (*ProtocolLifecycleBackend)(nil)
