package dispatch

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/placement"
)

// ReadDispatchRefusal checks the inner routing scope. The journal checks the
// outer issuer and operation. Never resolve a replacement owner by task ID.
func ReadDispatchRefusal(ctx context.Context, r admissionstore.Record, p daemonproto.DispatchRefusalReadParams, root, owner string, placements NamedPlacements, call func(context.Context, string, json.RawMessage) (json.RawMessage, error), check func(string) error) (json.RawMessage, func() error, error) {
	var parts []string
	if owner == "" || json.Unmarshal([]byte(r.Scope), &parts) != nil || len(parts) != 3 {
		return nil, nil, admissionstore.ErrConflict
	}
	if placement.Named(p.Placement) {
		if placements == nil {
			return nil, nil, admissionstore.ErrRefusalUnproven
		}
		provider, err := placements.ResolvePlacement(ctx, p.Placement)
		if err != nil {
			return nil, nil, err
		}
		frozen, err := decodeNamedSnapshot(r)
		expected := admissionScope(admissionScope(owner, p.Placement, root), provider.Owner, provider.Component, root)
		if err != nil || !provider.SameOwner || provider.Owner != owner || parts[1] != expected || frozen.ProviderID != "" && frozen.ProviderID != owner || frozen.Request.Labels[daemonproto.PlacementLabelProjectRoot] != root {
			return nil, nil, admissionstore.ErrConflict
		}
		call, check = provider.Call, provider.ValidateBindings
	} else if parts[1] != admissionScope(owner, "local", root) && parts[1] != admissionScope(owner, "remote", root) && parts[1] != admissionScope(owner, pushQueue, root) {
		return nil, nil, admissionstore.ErrConflict
	}
	if call == nil || check == nil {
		return nil, nil, admissionstore.ErrRefusalUnproven
	}
	validate := func() error { return check("dispatch refusal read") }
	if err := validate(); err != nil {
		return nil, nil, err
	}
	wire, err := json.Marshal(p)
	if err != nil {
		return nil, nil, err
	}
	raw, err := call(ctx, daemonproto.MethodDispatchRefusalRead, wire)
	if e := validate(); e != nil {
		return nil, nil, e
	}
	return raw, validate, err
}
