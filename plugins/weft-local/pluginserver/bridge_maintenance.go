package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/sqliteguard"
)

// The administrative backend is composed separately from runtime capabilities.
// Its factory must not open or repair storage. Target is an existing-only owner
// read, performed only after the operation-time operator check.
type maintenanceTransportBackend interface {
	Preflight(string, public.MaintenanceRequest) error
	Target(context.Context) (public.MaintenanceTarget, error)
	Call(context.Context, string, public.MaintenanceRequest, string) (public.MaintenanceResult, error)
}

func registerMaintenanceHandlers(registry *Registry, factory func() (maintenanceTransportBackend, error)) {
	for _, method := range public.MaintenanceMethods() {
		registry.Register("daemon", method, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			request, e := public.DecodeMaintenanceParams(method, raw)
			if e != nil {
				return nil, e
			}
			refuse := func(code, kind string) error {
				return public.MaintenanceError(code, kind, method, request.OperationID, request.Session.SessionID)
			}
			if factory == nil {
				return nil, refuse("METHOD_NOT_SUPPORTED", "maintenance_unsupported")
			}
			backend, e := factory()
			if e != nil {
				return nil, refuse("INTERNAL_ERROR", "maintenance_storage_unavailable")
			}
			if backend == nil {
				return nil, refuse("METHOD_NOT_SUPPORTED", "maintenance_unsupported")
			}
			// Reuse the audited release operation's process-principal rule. A caller's
			// label never supplies authentication, including for historical reads.
			principal, authorized := localOperatorPrincipal()
			if !authorized {
				return nil, refuse("UNAUTHORIZED", "maintenance_operator_required")
			}
			if request.Session.PrincipalID != "" && request.Session.PrincipalID != principal {
				return nil, refuse("FORBIDDEN", "maintenance_principal_mismatch")
			}
			if e = backend.Preflight(method, request); e != nil {
				return nil, maintenanceBridgeError(method, request, e)
			}
			target, e := backend.Target(ctx)
			if e != nil {
				return nil, maintenanceBridgeError(method, request, e)
			}
			if target != request.Session.Target {
				return nil, refuse("FORBIDDEN", "maintenance_owner_mismatch")
			}
			reply, e := backend.Call(ctx, method, request, principal)
			if e != nil {
				return nil, maintenanceBridgeError(method, request, e)
			}
			result, e := public.EncodeMaintenanceResult(method, reply)
			if e != nil {
				return nil, refuse("INTERNAL_ERROR", "maintenance_integrity_failure")
			}
			if _, e = public.DecodeMaintenanceResponse(method, request, result); e != nil {
				return nil, refuse("INTERNAL_ERROR", "maintenance_integrity_failure")
			}
			return result, nil
		})
	}
}

func maintenanceBridgeError(method string, request public.MaintenanceRequest, cause error) (result error) {
	defer func() {
		result = &maintenanceBridgeRefusal{result, &os.PathError{Op: "maintenance/provider", Path: "<redacted>", Err: &maintenanceBridgeCause{cause}}}
	}()

	var protocol *transport.ProtocolError
	if errors.As(cause, &protocol) {
		raw, e := json.Marshal(protocol.Details)
		if e == nil {
			details, e := public.DecodeMaintenanceErrorDetails(protocol.Code, raw)
			if e == nil && details.Method == method && details.OperationID == request.OperationID && details.SessionID == request.Session.SessionID {
				return protocol
			}
		}
	}
	var blocked *sqliteguard.MaintenanceError
	if errors.As(cause, &blocked) {
		if blocked.Reason == "writer_blocked" && blocked.SessionID != "" {
			refused := public.MaintenanceError("CONFLICT", "maintenance_writer_fenced", method, request.OperationID, blocked.SessionID)
			refused.Message += " session=" + blocked.SessionID
			return refused
		}
		if blocked.Reason == "source_drift" {
			return public.MaintenanceError("CONFLICT", "maintenance_source_drift", method, request.OperationID, request.Session.SessionID)
		}
		return public.MaintenanceError("INTERNAL_ERROR", "maintenance_integrity_failure", method, request.OperationID, request.Session.SessionID)
	}
	return public.MaintenanceError("INTERNAL_ERROR", "maintenance_storage_unavailable", method, request.OperationID, request.Session.SessionID)
}

// Formatting and the first ProtocolError stay public-stable; the diagnostic is
// local-only. The frame encoder serializes that ProtocolError, not its causes.
type maintenanceBridgeRefusal struct{ refusal, cause error }

func (e *maintenanceBridgeRefusal) Error() string   { return e.refusal.Error() }
func (e *maintenanceBridgeRefusal) Unwrap() []error { return []error{e.refusal, e.cause} }

type maintenanceBridgeCause struct{ cause error }

func (e *maintenanceBridgeCause) Error() string { return "provider maintenance operation failed" }
func (e *maintenanceBridgeCause) Unwrap() error { return e.cause }
