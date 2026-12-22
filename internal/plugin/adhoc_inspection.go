package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"reflect"

	"github.com/google/uuid"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin/bundled"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// adhocStoreRoot maps a source to the store that owns its ad hoc run state,
// mirroring the dispatch resolver so inspection finds the run it was asked for.
func adhocStoreRoot(ctx context.Context, inputs runtimepath.Inputs, root string) (string, error) {
	state, err := adhocstate.Resolve(ctx, inputs, root)
	if err != nil {
		return "", err
	}
	return state.StoreRoot, nil
}

const AdhocIssuerInspectionEnv = "WEFT_ADHOC_ISSUER_INSPECTION"
const AdhocIssuerInspectionVersion = "verification-only-v1"

// IssuerContextDeadlineExceededKind is the public issuer-context expiry refusal.
const IssuerContextDeadlineExceededKind = "adhoc_issuer_context_deadline_exceeded"

const (
	issuerContextExportSurface     = "issuer_context_export"
	adhocBindingRecoverySurface    = "adhoc_binding_recovery"
	workspaceHoldInspectionSurface = daemonproto.MethodWorkspaceRecoveryHolds
)

// IssuerContextFailure returns a fixed safe public description, never a provider
// cause or diagnostic. Wrapped errors remain private to their owning boundary.
func IssuerContextFailure(kind string) *ProtocolError {
	code, message := "CONFLICT", "ad hoc issuer inspection unavailable"
	switch kind {
	case "adhoc_issuer_context_invalid_argument":
		code, message = "INVALID_PARAMS", "specify --plugin and an absolute --root; --db and WEFT_DB are not supported"
	case "adhoc_issuer_context_plugin_unknown":
		code, message = "NOT_FOUND", "requested plugin is not installed"
	case "adhoc_issuer_context_plugin_inactive":
		message = "requested plugin is not the enabled preferred daemon provider"
	case "adhoc_issuer_context_unsupported":
		message = "requested provider does not serve the complete ad hoc v2 contract"
	case "adhoc_issuer_context_unavailable":
		code, message = "INTERNAL", "ad hoc issuer inspection failed; check provider configuration and availability"
	case IssuerContextDeadlineExceededKind:
		code, message = transport.ProtocolCodeTimeout, "Ad hoc issuer inspection exceeded its deadline. Check provider startup and store access, then retry."
	case "adhoc_issuer_context_missing":
		code, message = "NOT_FOUND", "no enrolled ad hoc issuer context; use weft adhoc enroll --root before export"
	case "adhoc_issuer_authority_absent":
		code, message = "NOT_FOUND", "no enrolled ad hoc issuer authority at the selected root; set WEFT_ADHOC_AUTHORITY_ROOT to the independent private authority root, then enroll or re-export"
	case "adhoc_issuer_authority_unsafe":
		code, message = "CONFLICT", "ad hoc issuer authority path is not a private owner-only directory or a regular file; repair its ownership and permissions or set WEFT_ADHOC_AUTHORITY_ROOT to a private authority root"
	case "adhoc_issuer_context_recovery_required":
		message = "ad hoc issuer requires separate recovery; export does not finalize witnesses"
	case "adhoc_issuer_context_inspection_unavailable":
	default:
		kind = "adhoc_issuer_context_unavailable"
		code, message = "INTERNAL", "ad hoc issuer inspection unavailable"
	}
	return daemonproto.ErrorWithKind(code, message, kind)
}

// DiscoverInspectionInventory preserves loader dedupe/enablement/precedence while
// reading metadata only. In particular it never calls MaterializeBundled.
func DiscoverInspectionInventory(root string) ([]DiscoveredPlugin, error) {
	disk, err := Discover(root, true)
	if err != nil {
		return nil, err
	}
	staged, err := stagedBundledInventory(slog.Default())
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	out := appendUniqueByName(nil, seen, disk)
	for _, item := range staged {
		dp := DiscoveredPlugin{Manifest: item.manifest, Source: SourceBundled}
		out = appendUniqueByName(out, seen, []DiscoveredPlugin{dp})
	}
	embedded, err := DiscoverEmbedded()
	if err != nil {
		return nil, err
	}
	out = appendUniqueByName(out, seen, embedded)
	return out, nil
}

func inspectionSelection(root, id string, requireStorageOwner bool) (DiscoveredPlugin, []DiscoveredPlugin, *config.Config, error) {
	resolved, err := config.Resolve(root)
	if err != nil {
		return DiscoveredPlugin{}, nil, nil, err
	}
	inventory, err := DiscoverInspectionInventory(root)
	if err != nil {
		return DiscoveredPlugin{}, nil, nil, err
	}
	disabled, err := ResolveDisabledSet(root, resolved.Config)
	if err != nil {
		return DiscoveredPlugin{}, nil, nil, err
	}
	known := false
	eligible := make([]DiscoveredPlugin, 0, len(inventory))
	candidates := make(map[string]*ManagedPlugin)
	for _, dp := range inventory {
		known = known || dp.Manifest.Name == id
		if _, off := disabled[dp.Manifest.Name]; off {
			continue
		}
		eligible = append(eligible, dp)
		candidates[dp.Manifest.Name] = &ManagedPlugin{Discovered: dp, State: StateLoaded}
	}
	components := []string{"daemon"}
	if requireStorageOwner {
		components = append(components, "storage")
	}
	owners := rankedOwnershipForComponents(candidates, components, true)
	winner := owners["daemon"]
	if requireStorageOwner && (winner == "" || owners["storage"] != winner) {
		// Ad hoc provider calls use the daemon binding. A split binding cannot
		// establish that the storage owner's reply covers the original custody.
		return DiscoveredPlugin{}, nil, nil, errors.New("workspace recovery requires the same storage and daemon owner")
	}
	if id == "" && winner != "" {
		return candidates[winner].Discovered, eligible, resolved.Config, nil
	}
	if !known {
		return DiscoveredPlugin{}, nil, nil, IssuerContextFailure("adhoc_issuer_context_plugin_unknown")
	}
	if winner != id {
		if dp := candidates[id]; dp != nil && dp.Discovered.Manifest.Components.Get("daemon") == nil {
			return DiscoveredPlugin{}, nil, nil, IssuerContextFailure("adhoc_issuer_context_unsupported")
		}
		return DiscoveredPlugin{}, nil, nil, IssuerContextFailure("adhoc_issuer_context_plugin_inactive")
	}
	return candidates[id].Discovered, eligible, resolved.Config, nil
}

func existingInspectionRuntime(dp DiscoveredPlugin) (DiscoveredPlugin, error) {
	if dp.Source != SourceBundled {
		return dp, nil
	}
	entries, size, err := bundled.Inventory()
	if err != nil || size > bundled.MaxAggregateBytes {
		return dp, IssuerContextFailure("adhoc_issuer_context_inspection_unavailable")
	}
	indexed := make(map[string]bundled.Entry, len(entries))
	for _, entry := range entries {
		indexed[entry.Path] = entry
	}
	digest, short, err := bundledPayloadDigest(dp.Manifest.Name, dp.Manifest, indexed)
	if err != nil {
		return dp, err
	}
	root, _, err := bundledCacheRoot()
	if err != nil {
		return dp, err
	}
	if err = validateBundledRuntimeCache(root); err != nil {
		return dp, err
	}
	directory := pluginContentVersionDir(root, dp.Manifest.Name, dp.Manifest.Version, short)
	valid, err := verifiedBundledCache(dp.Manifest.Name, dp.Manifest, directory, indexed, digest)
	if err != nil || !valid {
		return dp, IssuerContextFailure("adhoc_issuer_context_inspection_unavailable")
	}
	return bundledDiscoveredPlugin(dp.Manifest, directory), nil
}

// AdhocIssuerInspection owns one private, daemon-only provider session. No App,
// unrelated component, persistent host service or provider effect is constructed.
type AdhocIssuerInspection struct {
	manager  *PluginManager
	router   *ComponentRouter
	binding  ComponentBinding
	selected DiscoveredPlugin
	root, id string
	surface  string
}

// OpenAdhocIssuerInspection exports an enrolled issuer for operator
// provisioning. Enrollment is a source-local administrative surface, so this
// reads the source's own journal; dispatch-time state resolution is separate.
func OpenAdhocIssuerInspection(ctx context.Context, root, id string, _ runtimepath.Inputs, buildSnapshot func(string, *config.Config, []DiscoveredPlugin) coreplugin.ConfigSnapshot) (_ *AdhocIssuerInspection, err error) {
	selected, inventory, cfg, err := inspectionSelection(root, id, false)
	if err != nil {
		return nil, err
	}
	return openReadOnlyAdhocInspection(ctx, root, root, storepaths.ForProjectStore("", root).ProjectDB(), issuerContextExportSurface, selected, inventory, cfg, buildSnapshot)
}

// OpenWorkspaceRecoveryInspection returns a nil session with no error only when
// the resolved owner has no hold declaration. An unavailable declaration or
// session is an error, since reclaim cannot verify provider custody in that case.
func OpenWorkspaceRecoveryInspection(ctx context.Context, root string, inputs runtimepath.Inputs, buildSnapshot func(string, *config.Config, []DiscoveredPlugin) coreplugin.ConfigSnapshot) (*AdhocIssuerInspection, error) {
	selected, inventory, cfg, err := inspectionSelection(root, "", true)
	if err != nil {
		return nil, err
	}
	version, declared := selected.Manifest.Components.Get("daemon").Config[daemonproto.MethodWorkspaceRecoveryHolds]
	if !declared {
		return nil, nil
	}
	if version != "v1" {
		return nil, IssuerContextFailure("adhoc_issuer_context_inspection_unavailable")
	}
	storeRoot, err := adhocStoreRoot(ctx, inputs, root)
	if err != nil {
		return nil, err
	}
	// Recovery gives the selected provider the source, leaving store discovery
	// to that provider. BuildPluginEnvironment overrides any ambient WEFT_DB.
	return openReadOnlyAdhocInspection(ctx, root, storeRoot, "", workspaceHoldInspectionSurface, selected, inventory, cfg, buildSnapshot)
}

func openReadOnlyAdhocInspection(ctx context.Context, root, storeRoot, dbPath, surface string, selected DiscoveredPlugin, inventory []DiscoveredPlugin, cfg *config.Config, buildSnapshot func(string, *config.Config, []DiscoveredPlugin) coreplugin.ConfigSnapshot) (*AdhocIssuerInspection, error) {
	component := selected.Manifest.Components.Get("daemon")
	if selected.Manifest.Transport != "stdio" || selected.Source == SourceEmbedded || component.Config["adhoc_issuer_inspection"] != AdhocIssuerInspectionVersion {
		return nil, IssuerContextFailure("adhoc_issuer_context_inspection_unavailable")
	}
	original := selected
	// Recovery can prepare the selected executable on a cold cache. Issuer
	// export must leave the cache untouched, even when the runtime is absent.
	resolveRuntime := existingInspectionRuntime
	if surface == workspaceHoldInspectionSurface {
		resolveRuntime = bindingRecoveryRuntime
	}
	selected, err := resolveRuntime(selected)
	if err != nil {
		return nil, err
	}
	return openSelectedAdhocDaemon(ctx, root, storeRoot, dbPath, surface, original, selected, inventory, cfg, buildSnapshot)
}

// WorkspaceRecoveryHolds reads the selected daemon owner's retained custody.
func (s *AdhocIssuerInspection) WorkspaceRecoveryHolds(ctx context.Context) (daemonproto.WorkspaceRecoveryHolds, error) {
	raw, err := s.call(ctx, daemonproto.MethodWorkspaceRecoveryHolds, json.RawMessage(`{}`))
	// An owner or declaration change during the request takes precedence over
	// both a usable reply and an ordinary inspection failure.
	if bindingErr := s.router.ValidateBindings(s.surface); bindingErr != nil {
		return daemonproto.WorkspaceRecoveryHolds{}, bindingErr
	}
	if err != nil {
		return daemonproto.WorkspaceRecoveryHolds{}, err
	}
	result, err := daemonproto.DecodeWorkspaceRecoveryHolds(raw)
	if err != nil {
		return daemonproto.WorkspaceRecoveryHolds{}, err
	}
	for _, hold := range result.Holds {
		if hold.SourceRoot != "" && hold.SourceRoot != s.root {
			return daemonproto.WorkspaceRecoveryHolds{}, errors.New("workspace recovery hold names a different source")
		}
	}
	return result, nil
}

func openSelectedAdhocDaemon(ctx context.Context, root, storeRoot, dbPath, surface string, original, selected DiscoveredPlugin, inventory []DiscoveredPlugin, cfg *config.Config, buildSnapshot func(string, *config.Config, []DiscoveredPlugin) coreplugin.ConfigSnapshot) (_ *AdhocIssuerInspection, err error) {
	id := selected.Manifest.Name
	for i := range inventory {
		if inventory[i].Manifest.Name == id {
			inventory[i] = selected
		}
	}
	if buildSnapshot == nil {
		return nil, IssuerContextFailure("adhoc_issuer_context_inspection_unavailable")
	}
	snapshot := buildSnapshot(storeRoot, cfg, []DiscoveredPlugin{selected})
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return nil, err
	}
	credentials := make(map[string]string)
	for _, name := range CredentialEnvKeys() {
		credentials[name] = os.Getenv(name)
	}
	env := BuildPluginEnvironment(storeRoot, dbPath, string(raw), credentials, CredentialEnvKeys(), selected.Manifest)
	selected.Env, selected.BlockedEnv = env.Env, env.BlockedEnv
	for _, key := range coreplugin.LeaseRootEnvKeys {
		selected.Env[key] = ""
	}
	selected.Env[AdhocIssuerInspectionEnv] = ""
	if surface != adhocBindingRecoverySurface {
		selected.Env[AdhocIssuerInspectionEnv] = AdhocIssuerInspectionVersion
	}
	AttachAdhocReferenceEnvironment([]DiscoveredPlugin{selected})
	pm := NewPluginManager()
	defer func() {
		if err != nil {
			err = errors.Join(err, closeInspectionManager(pm))
		}
	}() // Also join a failed startup; ordinary Manager.Close closes active owners only.
	if err = pm.LoadSubset([]DiscoveredPlugin{selected}, inventory); err != nil {
		return nil, err
	}
	owner, _ := pm.GetPlugin(id)
	private, ok := owner.Transport.(interface{ EnablePrivateDiagnostics() })
	if !ok {
		return nil, IssuerContextFailure("adhoc_issuer_context_inspection_unavailable")
	}
	private.EnablePrivateDiagnostics()
	if err = ApplyAdhocReferenceEnvironment(ctx, pm, root); err != nil {
		return nil, err
	}
	activationContext := context.Background()
	if surface == issuerContextExportSurface {
		activationContext = ctx
	}
	if _, err = pm.reconcileSubset(activationContext, snapshot, []string{"daemon"}); err != nil {
		if surface == issuerContextExportSurface && errors.Is(err, ErrHandshakeTimeout) {
			if ctx.Err() == context.Canceled {
				return nil, errors.Join(context.Canceled, err)
			}
			return nil, errors.Join(context.DeadlineExceeded, err)
		}
		return nil, err
	}
	binding := pm.ComponentBindings("daemon")[0]
	if err = binding.Validate(); err != nil {
		return nil, err
	}
	router := NewPinnedComponentRouter(NewComponentRouter(pm), []ComponentBinding{binding}, func(string) error {
		if surface != issuerContextExportSurface {
			now, _, _, err := inspectionSelection(root, id, surface == workspaceHoldInspectionSurface)
			if err != nil || now.Source != original.Source || now.Dir != original.Dir || !reflect.DeepEqual(now.Manifest, original.Manifest) {
				return &DaemonBindingsChangedError{Surface: surface, OldOwner: binding.Owner, Reason: "selected provider inventory changed"}
			}
		}
		if !binding.Same(pm.ComponentBindings("daemon")[0]) {
			return &DaemonBindingsChangedError{Surface: surface, OldOwner: binding.Owner, NewOwner: pm.ComponentBindings("daemon")[0].Owner, Reason: "selected provider binding changed"}
		}
		return binding.Validate()
	})
	return &AdhocIssuerInspection{manager: pm, router: router, binding: binding, selected: original, root: root, id: id, surface: surface}, nil
}

func (s *AdhocIssuerInspection) Contract(ctx context.Context) (daemonproto.AdhocContractResult, error) {
	var empty daemonproto.AdhocContractResult
	raw, err := s.call(ctx, daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
	if err != nil {
		var protocol *ProtocolError
		if errors.As(err, &protocol) {
			if protocol.Code == "METHOD_NOT_FOUND" || protocol.Code == "NOT_FOUND" && protocol.ErrorKind() == "method_not_found" {
				return empty, IssuerContextFailure("adhoc_issuer_context_unsupported")
			}
			if _, hasKind := protocol.Details[daemonproto.ErrorKindDetailKey]; protocol.Code == transport.ProtocolCodeTimeout && !hasKind {
				return empty, IssuerContextFailure(IssuerContextDeadlineExceededKind)
			}
		}
		return empty, err
	}
	contract, err := daemonproto.DecodeAdhocContractResult(raw)
	if err != nil {
		return empty, IssuerContextFailure("adhoc_issuer_context_unsupported")
	}
	return contract, nil
}

func (s *AdhocIssuerInspection) call(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	response, err := s.router.RouteDaemon(WithPrivateDiagnostics(ctx), &Request{Type: TypeRequest, Component: "daemon", Method: method, Params: raw, RequestID: uuid.NewString()})
	if err != nil {
		return nil, err
	}
	return daemonproto.DecodeDaemonResponse(method, response)
}

func (s *AdhocIssuerInspection) Validate() error {
	selected, _, _, err := inspectionSelection(s.root, s.id, s.surface == workspaceHoldInspectionSurface)
	if err != nil {
		return &DaemonBindingsChangedError{Surface: s.surface, OldOwner: s.id, Reason: "inspection inventory no longer resolves"}
	}
	if selected.Source != s.selected.Source || selected.Dir != s.selected.Dir || !reflect.DeepEqual(selected.Manifest, s.selected.Manifest) || !s.binding.Same(s.manager.ComponentBindings("daemon")[0]) {
		return &DaemonBindingsChangedError{Surface: s.surface, OldOwner: s.id, NewOwner: selected.Manifest.Name, Reason: "inspection inventory or provider binding changed"}
	}
	return s.router.ValidateBindings(s.surface)
}

func (s *AdhocIssuerInspection) Close() error { return closeInspectionManager(s.manager) }

func closeInspectionManager(pm *PluginManager) error {
	pm.closeDaemonRouting()
	var err error
	for _, owner := range pm.AllPlugins() {
		if owner.Transport != nil {
			err = errors.Join(err, owner.Transport.Close())
		}
	}
	return err
}
