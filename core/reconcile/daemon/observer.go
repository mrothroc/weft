// Package daemon adapts an authorized, pinned daemon route to reconcile.Observer.
package daemon

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/result"
	"wefthq.dev/weft/core/timefmt"
)

// Route must verify ownership and capability before admission and on return.
// It must wrap binding changes in a reconcile.Refusal retaining their cause.
type Route func(context.Context, *transport.Request) (*transport.Response, error)

var _ reconcile.Observer = Route(nil)

func (route Route) call(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	if route == nil {
		return nil, &reconcile.Refusal{Reason: "owner_unavailable", Diagnostic: "select an observation provider"}
	}
	req := &transport.Request{Type: transport.TypeRequest, Component: "daemon", Method: method, Params: raw, RequestID: uuid.NewString()}
	if deadline, ok := ctx.Deadline(); ok {
		req.Deadline = timefmt.Format(deadline)
	}
	resp, err := route(ctx, req)
	if err == nil {
		if resp != nil && (resp.RequestID != req.RequestID || resp.Type != transport.TypeResponse) {
			return nil, &reconcile.Refusal{Reason: "snapshot_mismatch", Diagnostic: "unexpected observation response"}
		}
		raw, err = daemonproto.DecodeDaemonResponse(method, resp)
	}
	if err != nil {
		return nil, routeError(err)
	}
	return raw, nil
}

func routeError(err error) error {
	var refusal *reconcile.Refusal
	if errors.As(err, &refusal) {
		return err
	}
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) {
		return err
	}
	reason := pe.ErrorKind()
	switch pe.Code {
	case transport.ProtocolCodeUnauthorized, transport.ProtocolCodeForbidden:
		reason = "access_denied"
	case transport.ProtocolCodeConflict:
		reason = "snapshot_mismatch"
	case transport.ProtocolCodeNotFound:
		reason = "entity_not_found"
	}
	switch reason {
	case "snapshot_mismatch", "access_denied", "entity_not_found", "state_unmapped", "lifecycle_unsupported", "snapshot_unavailable", "owner_unavailable":
		return &reconcile.Refusal{Reason: reason, Diagnostic: "check read access and refresh the entity", Cause: err}
	}
	return err
}

func (route Route) Snapshot(ctx context.Context, ref entity.Ref) (reconcile.Snapshot, error) {
	p := daemonproto.ReconcileSnapshotParams{Entity: ref}
	raw, err := json.Marshal(p)
	if err != nil {
		return reconcile.Snapshot{}, err
	}
	if _, err = daemonproto.DecodeReconcileSnapshotParams(raw); err != nil {
		return reconcile.Snapshot{}, err
	}
	raw, err = route.call(ctx, daemonproto.MethodReconcileSnapshot, raw)
	if err != nil {
		return reconcile.Snapshot{}, err
	}
	return daemonproto.DecodeReconcileSnapshotResult(raw, p)
}

func (route Route) ObserveGate(ctx context.Context, o reconcile.Observation) (result.Result, error) {
	p := daemonproto.ReconcileObserveParams{Observation: o, ObserveOnly: true}
	raw, err := json.Marshal(p)
	if err != nil {
		return result.Result{}, err
	}
	if _, err = daemonproto.DecodeReconcileObserveParams(raw); err != nil {
		return result.Result{}, err
	}
	raw, err = route.call(ctx, daemonproto.MethodReconcileObserveGate, raw)
	if err != nil {
		return result.Result{}, err
	}
	r, err := daemonproto.DecodeReconcileObserveResult(raw, p)
	if err != nil {
		return result.Result{}, err
	}
	return r.Result, nil
}

// Runtime reads the provider's view without taking a lease.
func (route Route) Runtime(ctx context.Context, id reconcile.Identity) (daemonproto.ReconcileRuntimeResult, error) {
	p := daemonproto.ReconcileRuntimeParams{Identity: id, ObserveOnly: true}
	var zero daemonproto.ReconcileRuntimeResult
	raw, err := json.Marshal(p)
	if err != nil {
		return zero, err
	}
	if _, err = daemonproto.DecodeReconcileRuntimeParams(raw); err != nil {
		return zero, err
	}
	raw, err = route.call(ctx, daemonproto.MethodReconcileRuntime, raw)
	if err != nil {
		return zero, err
	}
	return daemonproto.DecodeReconcileRuntimeResult(raw, p)
}

func (route Route) Actions(ctx context.Context, p daemonproto.ReconcileActionsParams) (daemonproto.ReconcileActionsResult, error) {
	var zero daemonproto.ReconcileActionsResult
	raw, err := json.Marshal(p)
	if err != nil {
		return zero, err
	}
	if _, err = daemonproto.DecodeReconcileActionsParams(raw); err != nil {
		return zero, err
	}
	raw, err = route.call(ctx, daemonproto.MethodReconcileActions, raw)
	if err != nil {
		return zero, err
	}
	return daemonproto.DecodeReconcileActionsResult(raw, p)
}
