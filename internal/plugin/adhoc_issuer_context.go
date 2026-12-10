package plugin

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// IssuerBootstrapReader exposes public data only; it confers no signing ability.
type IssuerBootstrapReader interface {
	ReferenceBootstrapForKey(context.Context, string, string) (daemonproto.AdhocIssuerBootstrap, error)
}

// AdhocIssuerContext is the closed host export, independent of launch/session
// authentication. Both issuer attachment and operator export use this snapshot.
type AdhocIssuerContext struct {
	Version int `json:"version"`
	daemonproto.AdhocAttachmentScope
	IssuerContext daemonproto.AdhocIssuerBootstrap `json:"issuer_context"`
}

// BuildAdhocIssuerContext is the single issuer-plus-scope assembly source. Scope
// stays provider-owned; issuer identity/key derivation stays authority-owned.
func BuildAdhocIssuerContext(ctx context.Context, source IssuerBootstrapReader, pluginID, root string, contract daemonproto.AdhocContractResult, keyID string) (AdhocIssuerContext, error) {
	var out AdhocIssuerContext
	raw, err := json.Marshal(contract)
	if err != nil {
		return out, err
	}
	if _, err = daemonproto.DecodeAdhocContractResult(raw); err != nil {
		return out, err
	}
	if contract.Audience != pluginID || contract.SourceRoot != root {
		return out, daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	bootstrap, err := source.ReferenceBootstrapForKey(ctx, pluginID, keyID)
	if err != nil {
		return out, err
	}
	raw, err = json.Marshal(bootstrap)
	if err != nil {
		return out, err
	}
	if _, err = daemonproto.DecodeAdhocIssuerBootstrap(raw); err != nil {
		return out, err
	}
	if len(bootstrap.Keys) != 1 || bootstrap.Audience != pluginID {
		return out, daemonproto.AdhocReferenceFailure("adhoc_reference_issuer_untrusted")
	}
	if keyID != "" {
		if _, ok := bootstrap.Keys[keyID]; !ok {
			return out, daemonproto.AdhocReferenceFailure("adhoc_reference_issuer_untrusted")
		}
	}
	bootstrap.Keys = maps.Clone(bootstrap.Keys)
	for id, key := range bootstrap.Keys {
		key.PublicKey = slices.Clone(key.PublicKey)
		bootstrap.Keys[id] = key
	}
	return AdhocIssuerContext{Version: 1, AdhocAttachmentScope: contract.AdhocAttachmentScope, IssuerContext: bootstrap}, nil
}
