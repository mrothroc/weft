package cli

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/plugin"
)

// routeDaemonMethod is the shared host→plugin round-trip for the "daemon"
// stdio component, used by every neutral daemon backend (scheduler queue/scope,
// transition preconditions, …). It marshals params, dispatches over
// RouteDaemon, applies the caller's protocol-error mapper, and decodes the
// result into out (nil out / null result is a no-op).
//
// idPrefix namespaces the generated RequestID per backend (e.g. "scheduler",
// "transition") for log correlation. mapErr maps a *plugin.ProtocolError (or
// transport error) into the backend's preferred error shape — scheduler maps to
// daemon.Queue sentinels, the transition backend surfaces the code descriptively.
func routeDaemonMethod(
	ctx context.Context,
	router *plugin.ComponentRouter,
	idPrefix, method string,
	params any,
	out any,
	mapErr func(error) error,
) error {
	if err := router.ValidateBindings(idPrefix + " " + method); err != nil {
		return err
	}
	rawParams, err := json.Marshal(params)
	if err != nil {
		if daemonproto.IsSchedulerLifecycleMethod(method) {
			return dispatch.SafeLifecycleDiagnostic(err)
		}
		return fmt.Errorf("encode %s params for %s: %w", idPrefix, method, err)
	}
	if method == daemonproto.MethodWorkerReleaseHold {
		if _, err := daemonproto.DecodeWorkerReleaseHoldParams(rawParams); err != nil {
			return err
		}
		ctx = plugin.WithPrivateDiagnostics(ctx)
	}
	if method == daemonproto.MethodWorkspaceRecoveryDiscardHeld {
		if _, err := daemonproto.DecodeWorkspaceRecoveryDiscardHeldParams(rawParams); err != nil {
			return err
		}
		ctx = plugin.WithPrivateDiagnostics(ctx)
	}
	var schedulerRequest any
	if daemonproto.IsSchedulerLifecycleMethod(method) {
		schedulerRequest, err = daemonproto.DecodeSchedulerLifecycleRequest(method, rawParams)
		if err != nil {
			return dispatch.SafeLifecycleDiagnostic(err)
		}
		ctx = plugin.WithPrivateDiagnostics(ctx)
	}
	resp, err := router.RouteDaemon(ctx, &plugin.Request{
		Type:      plugin.TypeRequest,
		Method:    method,
		Params:    rawParams,
		RequestID: uuid.NewString(),
	})
	if err != nil {
		if a, ok := daemonproto.SchedulerRequestAcquisition(schedulerRequest); ok {
			return dispatch.SafeLifecycleDiagnostic(daemonproto.DecodeSchedulerAcquisitionFencingError(err, a))
		}
		if schedulerRequest != nil {
			return dispatch.SafeLifecycleDiagnostic(mapErr(err))
		}
		return mapErr(err)
	}
	if resp == nil {
		return fmt.Errorf("daemon plugin %s returned nil response", method)
	}
	if resp.Error != nil {
		if a, ok := daemonproto.SchedulerRequestAcquisition(schedulerRequest); ok {
			return dispatch.SafeLifecycleDiagnostic(daemonproto.DecodeSchedulerAcquisitionFencingError(resp.Error, a))
		}
		if schedulerRequest != nil {
			return dispatch.SafeLifecycleDiagnostic(mapErr(resp.Error))
		}
		return mapErr(resp.Error)
	}
	if schedulerRequest != nil {
		if _, err = daemonproto.DecodeSchedulerLifecycleResponse(method, schedulerRequest, resp.Result); err != nil {
			return dispatch.SafeLifecycleDiagnostic(err)
		}
	}
	if method == daemonproto.MethodWorkerReleaseHold {
		if _, err := daemonproto.DecodeWorkerReleaseHoldResult(resp.Result); err != nil {
			return err
		}
	}
	if method == daemonproto.MethodWorkspaceRecoveryDiscardHeld {
		if _, err := daemonproto.DecodeWorkspaceRecoveryDiscardHeldResult(resp.Result); err != nil {
			return err
		}
	}
	if out == nil || len(resp.Result) == 0 || string(resp.Result) == "null" {
		return nil
	}
	if err := json.Unmarshal(resp.Result, out); err != nil {
		return fmt.Errorf("decode daemon plugin %s response: %w", method, err)
	}
	return nil
}
