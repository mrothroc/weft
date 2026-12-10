package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
)

// registerInactiveDecisionHandlers is explicit composition only. Normal boot
// never calls it and it adds no capability advertisement or production routing.
func (r *Registry) registerInactiveDecisionHandlers(decisions func() (public.OutsideDecisionBackend, error), settlement func() (public.DispatchSettlementBackend, error)) {
	r.registerInactiveSettlementHandlers(settlement)
	for _, method := range public.OutsideDecisionMethods() {
		r.Register(host.ComponentDaemon, method, func(ctx context.Context, raw json.RawMessage) (result json.RawMessage, err error) {
			defer func() {
				if recover() != nil {
					result = nil
					err = public.Error(host.CodeInternal, "provider decision handler failed")
				}
			}()
			request, err := public.DecodeOutsideDecisionRequest(method, raw)
			if err != nil {
				return nil, err
			}
			if method == public.MethodOutsideDecisionContract && !r.nativeDecisionMethodsComplete() {
				return nil, lifecycleBridgeUnavailable()
			}
			if decisions == nil {
				return nil, lifecycleBridgeUnavailable()
			}
			backend, err := decisions()
			if err != nil || backend == nil {
				return nil, lifecycleBridgeUnavailable()
			}
			var reply any
			switch p := request.(type) {
			case public.OutsideDecisionContractParams:
				reply, err = backend.Contract(ctx, p)
			case public.OutsideDecisionContextParams:
				reply, err = backend.Context(ctx, p)
			case public.OutsideDecisionInventoryParams:
				reply, err = backend.Inventory(ctx, p)
			case public.OutsideDecisionPublishParams:
				reply, err = backend.Publish(ctx, p)
			case public.OutsideDecisionPublicationReadParams:
				reply, err = backend.PublicationRead(ctx, p)
			case public.OutsideDecisionSelectionAuthorizeParams:
				reply, err = backend.SelectionAuthorize(ctx, p)
			case public.OutsideDecisionSelectionReadParams:
				reply, err = backend.SelectionRead(ctx, p)
			}
			if err != nil {
				return nil, nativeDecisionBridgeError(err)
			}
			result, err = json.Marshal(reply)
			if err != nil {
				return nil, public.Error(host.CodeInternal, "provider decision response unavailable")
			}
			if _, err = public.DecodeOutsideDecisionResponse(request, result); err != nil {
				return nil, err
			}
			return result, nil
		})
	}
}
func (r *Registry) nativeDecisionMethodsComplete() bool {
	methods := append([]string{host.MethodEnqueue, public.MethodDispatchLifecycleContract, public.MethodDispatchSettlementContract}, public.DispatchLifecycleMethods()...)
	methods = append(methods, public.OutsideDecisionMethods()...)
	methods = append(methods, public.DispatchSettlementMethods()...)
	return r.hasMethods(host.ComponentDaemon, methods)
}
func nativeDecisionBridgeError(err error) error {
	var pe *transport.ProtocolError
	if errors.As(err, &pe) {
		switch pe.Code {
		case public.CodeInvalidParams, "CONFLICT", "NOT_FOUND", "METHOD_NOT_SUPPORTED":
			return public.ErrorWithKind(pe.Code, "provider decision request refused", pe.ErrorKind())
		}
	}
	return public.Error(host.CodeInternal, "provider decision request failed")
}
