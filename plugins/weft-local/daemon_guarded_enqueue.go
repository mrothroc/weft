package weftlocal

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (p *Plugin) handleGuardedDaemonEnqueue(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	request, err := decodeGuardedDaemonRequest(raw)
	if err != nil {
		return nil, err
	}
	port, ok := p.store.(storage.DispatchAdmissionStore)
	if !ok {
		return nil, daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "guarded dispatch storage is required", daemonproto.ErrorKindLifecycleRequired)
	}
	result, err := port.SubmitDispatch(ctx, raw, service.SchedulerDispatchAdmissionPolicy(request.LifecycleBinding.RepoRoot))
	if err != nil {
		return nil, guardedDaemonEnqueueError(err, request)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, daemonproto.Error(hostproto.CodeInternal, "dispatch acceptance unavailable")
	}
	if _, err = hostproto.DecodeGuardedEnqueueResult(encoded, request); err != nil {
		return nil, daemonproto.Error(hostproto.CodeInternal, "dispatch acceptance unavailable")
	}
	return encoded, nil
}
func guardedDaemonEnqueueError(err error, request hostproto.EnqueueParams) error {
	var pe *ProtocolError
	if errors.As(err, &pe) {
		if pe.ErrorKind() == daemonproto.ErrorKindAdmissionPolicyRefused {
			raw, e := json.Marshal(pe.Details)
			if e != nil {
				return daemonproto.Error(hostproto.CodeInternal, "dispatch admission failed")
			}
			var refusal daemonproto.DispatchAdmissionPolicyRefusal
			if e = jsonstrict.Decode(raw, &refusal, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)); e == nil && request.LifecycleBinding != nil && request.LifecycleHandle != nil && refusal.Binding == *request.LifecycleBinding && refusal.Generation == request.LifecycleHandle.Generation && refusal.ClaimID == request.LifecycleHandle.ClaimID && refusal.AcceptanceEffectID == request.AcceptanceEffectID && refusal.RequestDigest == request.RequestDigest {
				if safe, e := daemonproto.EncodeDispatchAdmissionPolicyRefusal(refusal); e == nil {
					return safe
				}
			}
			return daemonproto.Error(hostproto.CodeInternal, "dispatch admission failed")
		}
		if safe := guardedAdmissionKind(pe.ErrorKind()); safe != nil {
			return safe
		}
	}
	var reason interface{ Reason() string }
	if errors.As(err, &reason) {
		if safe := guardedAdmissionKind(reason.Reason()); safe != nil {
			return safe
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return daemonproto.Error(transport.ProtocolCodeTimeout, "the request exceeded its deadline")
	}
	return daemonproto.Error(hostproto.CodeInternal, "dispatch admission failed")
}
func guardedAdmissionKind(kind string) error {
	switch kind {
	case daemonproto.ErrorKindLifecycleRequired:
		return daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "guarded dispatch storage is required", kind)
	case daemonproto.ErrorKindLifecycleFenced, daemonproto.ErrorKindLifecycleConflict, daemonproto.ErrorKindLifecycleNamespace, daemonproto.ErrorKindSessionOwnership, daemonproto.ErrorKindSessionReserved:
		return daemonproto.ErrorWithKind("CONFLICT", "dispatch admission refused", kind)
	}
	return nil
}

func decodeGuardedDaemonRequest(raw json.RawMessage) (hostproto.EnqueueParams, error) {
	p, err := hostproto.DecodeGuardedEnqueueParams(raw)
	if err != nil {
		return p, err
	}
	var request dispatch.EnqueueRequest
	if err = jsonstrict.Decode(p.Request, &request, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)); err != nil {
		pe := daemonproto.ErrorWithKind(daemonproto.CodeInvalidParams, "dispatch request refused", "strict_json_upgrade_required")
		pe.Details["rule"] = "enqueue_request"
		return p, pe
	}
	return p, nil
}
