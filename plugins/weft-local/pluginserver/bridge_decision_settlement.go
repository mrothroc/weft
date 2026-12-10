package pluginserver

import (
	"context"
	"encoding/json"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
)

func (r *Registry) registerInactiveSettlementHandlers(factory func() (public.DispatchSettlementBackend, error)) {
	methods := append([]string{public.MethodDispatchSettlementContract}, public.DispatchSettlementMethods()...)
	for _, method := range methods {
		r.Register(host.ComponentDaemon, method, func(ctx context.Context, raw json.RawMessage) (result json.RawMessage, err error) {
			defer func() {
				if recover() != nil {
					result = nil
					err = public.Error(host.CodeInternal, "provider settlement handler failed")
				}
			}()
			request, err := public.DecodeDispatchSettlementRequest(method, raw)
			if err != nil {
				return nil, err
			}
			if method == public.MethodDispatchSettlementContract && !r.nativeDecisionMethodsComplete() {
				return nil, lifecycleBridgeUnavailable()
			}
			if factory == nil {
				return nil, lifecycleBridgeUnavailable()
			}
			backend, err := factory()
			if err != nil || backend == nil {
				return nil, lifecycleBridgeUnavailable()
			}
			var reply any
			switch p := request.(type) {
			case public.DispatchLifecycleContractParams:
				reply, err = backend.Contract(ctx)
			case public.DispatchSettlementPendingParams:
				reply, err = backend.ListPending(ctx, p)
			case public.DispatchLifecycleReadParams:
				reply, err = backend.Read(ctx, p)
			case public.DispatchSettlementApplyParams:
				reply, err = backend.Apply(ctx, p)
			}
			if err != nil {
				return nil, nativeDecisionBridgeError(err)
			}
			result, err = json.Marshal(reply)
			if err != nil {
				return nil, public.Error(host.CodeInternal, "provider settlement response unavailable")
			}
			if _, err = public.DecodeDispatchSettlementResponse(request, result); err != nil {
				return nil, err
			}
			return result, nil
		})
	}
}
