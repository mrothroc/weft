package plugin

import (
	"context"
	"encoding/json"
	"log/slog"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin/bundled"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type AdhocRecoverySession struct {
	session *AdhocIssuerInspection
	call    func(context.Context, string, json.RawMessage) (json.RawMessage, error)
}

func OpenAdhocRecoverySession(ctx context.Context, root, id string, inputs runtimepath.Inputs, authority IssuerBootstrapReader, buildSnapshot func(string, *config.Config, []DiscoveredPlugin) coreplugin.ConfigSnapshot) (*AdhocRecoverySession, error) {
	original, inventory, cfg, err := inspectionSelection(root, id, false)
	if err != nil {
		return nil, err
	}
	if original.Manifest.Transport != "stdio" || original.Source == SourceEmbedded {
		return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_provider_unavailable")
	}
	selected, err := bindingRecoveryRuntime(original)
	if err != nil {
		return nil, err
	}
	storeRoot, err := adhocStoreRoot(ctx, inputs, root)
	if err != nil {
		return nil, err
	}
	dbPath := storepaths.ForProjectStore("", storeRoot).ProjectDB()
	session, err := openSelectedAdhocDaemon(ctx, root, storeRoot, dbPath, adhocBindingRecoverySurface, original, selected, inventory, cfg, buildSnapshot)
	if err != nil {
		return nil, err
	}
	return &AdhocRecoverySession{session: session, call: session.router.AdhocAuthorityCall(authority, root, session.call)}, nil
}

func bindingRecoveryRuntime(selected DiscoveredPlugin) (DiscoveredPlugin, error) {
	if selected.Source != SourceBundled {
		return selected, nil
	}
	staged, err := stagedBundledInventory(slog.Default())
	if err != nil {
		return selected, err
	}
	entries, size, err := bundled.Inventory()
	if err != nil || size > bundled.MaxAggregateBytes {
		return selected, daemonproto.AdhocReferenceFailure("adhoc_reference_provider_unavailable")
	}
	index := make(map[string]bundled.Entry, len(entries))
	for _, entry := range entries {
		index[entry.Path] = entry
	}
	for _, candidate := range staged {
		if candidate.manifest.Name != selected.Manifest.Name {
			continue
		}
		resolved, _, err := materializeOneWithOutcome(slog.Default(), candidate.dirName, candidate.manifest, index)
		return resolved, err
	}
	return selected, daemonproto.AdhocReferenceFailure("adhoc_reference_provider_unavailable")
}

func (s *AdhocRecoverySession) Call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	switch method {
	case daemonproto.MethodTaskAdhocContract, daemonproto.MethodTaskAdhocScope,
		daemonproto.MethodTaskAdhocInspect, daemonproto.MethodTaskAdhocCancel, daemonproto.MethodTaskAdhocRelease, daemonproto.MethodTaskAdhocAuditedRelease:
	default:
		return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return s.call(ctx, method, params)
}

func (s *AdhocRecoverySession) Close() error { return s.session.Close() }
