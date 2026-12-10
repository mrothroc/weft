package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

func registerDispatchLifecycleHandlers(r *Registry, factory func() (daemonproto.DispatchLifecycleBackend, error)) {
	methods := append([]string{daemonproto.MethodDispatchLifecycleContract}, daemonproto.DispatchLifecycleMethods()...)
	for _, method := range methods {
		r.Register(hostproto.ComponentDaemon, method, func(ctx context.Context, raw json.RawMessage) (result json.RawMessage, err error) {
			defer func() {
				if recover() != nil {
					result = nil
					err = daemonproto.Error(hostproto.CodeInternal, "dispatch lifecycle handler failed")
				}
			}()
			request, err := daemonproto.DecodeDispatchLifecycleRequest(method, raw)
			if err != nil {
				return nil, err
			}
			// Registry capability is checked on each contract response, never cached.
			if method == daemonproto.MethodDispatchLifecycleContract {
				if !r.hasMethods(hostproto.ComponentDaemon, append([]string{hostproto.MethodEnqueue}, daemonproto.DispatchLifecycleMethods()...)) {
					return nil, lifecycleBridgeUnavailable()
				}
			}
			backend, err := factory()
			if err != nil || backend == nil {
				return nil, lifecycleBridgeUnavailable()
			}
			var reply any
			switch p := request.(type) {
			case daemonproto.DispatchLifecycleContractParams:
				reply, err = backend.Contract(ctx)
			case daemonproto.DispatchLifecycleOpenParams:
				reply, err = backend.Open(ctx, p)
			case daemonproto.DispatchLifecycleReadParams:
				reply, err = backend.Read(ctx, p)
			case daemonproto.DispatchLifecycleApplyParams:
				reply, err = backend.Apply(ctx, p)
			case daemonproto.WorkSessionReserveParams:
				reply, err = backend.Reserve(ctx, p)
			case daemonproto.WorkSessionReleaseParams:
				reply, err = backend.Release(ctx, p)
			}
			if err != nil {
				return nil, lifecycleBridgeError(err)
			}
			result, err = json.Marshal(reply)
			if err != nil {
				return nil, daemonproto.Error(hostproto.CodeInternal, "dispatch lifecycle result unavailable")
			}
			if _, err = daemonproto.DecodeDispatchLifecycleResponse(request, result); err != nil {
				return nil, err
			}
			return result, nil
		})
	}
}

func lifecycleBridgeUnavailable() error {
	return daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "provider lifecycle receipts require storage support", daemonproto.ErrorKindLifecycleRequired)
}

func releasePolicyProtocolError(err error) *transport.ProtocolError {
	var unchecked *taskpolicy.ReleaseCheckRequiredError
	if errors.As(err, &unchecked) {
		return daemonproto.ErrorWithKind(transport.ProtocolCodeInvalid, unchecked.Error(), "release_check_required")
	}
	var release *taskpolicy.ReleaseStateMismatch
	if errors.As(err, &release) {
		return daemonproto.ErrorWithKind(transport.ProtocolCodeInvalid, release.Error(), "release_not_in_progress")
	}
	return nil
}

func lifecycleBridgeError(err error) error {
	if policy := releasePolicyProtocolError(err); policy != nil {
		return policy
	}
	var pe *transport.ProtocolError
	if errors.As(err, &pe) {
		switch pe.ErrorKind() {
		case daemonproto.ErrorKindLifecycleRequired, daemonproto.ErrorKindLifecycleFenced, daemonproto.ErrorKindLifecycleConflict, daemonproto.ErrorKindLifecycleNamespace, daemonproto.ErrorKindSessionOwnership, daemonproto.ErrorKindSessionReserved:
			return daemonproto.ErrorWithKind(transport.ProtocolCodeConflict, "dispatch lifecycle request refused", pe.ErrorKind())
		}
	}
	return daemonproto.Error(hostproto.CodeInternal, "dispatch lifecycle request failed")
}
