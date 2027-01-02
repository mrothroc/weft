package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"wefthq.dev/weft/core/jsonstrict"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/embeddedstorage"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	service "wefthq.dev/weft/plugins/weft-local/internal/service"
)

// RegisterPluginHandlers registers all weft-local tool handlers into the
// registry, bridging the (component=toolName, method=action) transport
// convention to the existing Plugin.HandleRequest(ctx, toolName, params)
// convention.
//
// For each known tool, it registers a handler for each supported action. The
// bridge always writes the transport method as the "action" field in params
// so existing handlers see their expected envelope format regardless of what
// the caller sent.
//
// It returns the sorted list of component names that were registered so that
// callers can use it to populate the InitResponse.Components list without
// duplicating the tool mapping.
func RegisterPluginHandlers(r *Registry, p *weftlocal.Plugin) []string {
	tools := embeddedToolCatalog()

	for component, actions := range tools {
		for _, action := range actions {
			component := component
			action := action
			r.Register(component, action, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
				if component == daemonproto.ComponentDaemon {
					result, err := p.HandleComponentRequest(ctx, component, action, params)
					if err != nil {
						return nil, bridgeError(err)
					}
					return result, nil
				}
				injected, err := injectAction(action, params)
				if err != nil {
					return nil, bridgeError(err)
				}
				result, err := p.HandleRequest(ctx, component, injected)
				if err != nil {
					return nil, bridgeError(err)
				}
				return result, nil
			})
		}
	}

	r.Register(daemonproto.ComponentDaemon, public.MethodReconcilePrerequisites, bridgeHandlerErrors(func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		return embeddedstorage.ReleasePrerequisites(ctx, p.DaemonCapabilities().ProjectRoot(), raw, p.ReadReconcile)
	}))
	r.Register(daemonproto.ComponentDaemon, public.MethodReconcileActions, bridgeHandlerErrors(func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		return embeddedstorage.ReleaseActions(ctx, p.DaemonCapabilities().ProjectRoot(), raw, p.ReadReconcile)
	}))
	for _, method := range []string{public.MethodReconcileSnapshot, public.MethodReconcileObserveGate, public.MethodReconcileRuntime} {
		r.Register(daemonproto.ComponentDaemon, method, bridgeHandlerErrors(func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			return embeddedstorage.ReconcileRelease(ctx, method, raw, p.ReadReconcile)
		}))
	}
	r.Register(daemonproto.ComponentDaemon, public.MethodRunContinuationV1, bridgeHandlerErrors(p.RunContinuation))
	// Negotiation is a daemon control method, not a public tool action.
	r.Register(daemonproto.ComponentDaemon, daemonproto.MethodRunContract, bridgeHandlerErrors(func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return p.HandleComponentRequest(ctx, daemonproto.ComponentDaemon, daemonproto.MethodRunContract, params)
	}))
	registerDispatchLifecycleHandlers(r, p.DaemonCapabilities().NewDispatchLifecycleBackend)
	r.Register(daemonproto.ComponentDaemon, public.MethodEnvironmentProblems, bridgeHandlerErrors(p.EnvironmentProblems))
	r.Register(daemonproto.ComponentDaemon, public.MethodLocalPendingEscalations, bridgeHandlerErrors(func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		request, err := public.DecodeLocalPendingEscalationsParams(raw)
		if err != nil {
			return nil, err
		}
		rows, err := p.PendingEscalations(ctx, request.TaskID)
		if err != nil {
			return nil, err
		}
		return json.Marshal(rows)
	}))

	// Register the legacy (component=tools, method=handle) dispatcher so that
	// hosts using PluginProxyTool with the default "tools" component (the path
	// taken when a bundle tool entry has no explicit component: field) can still
	// route to this subprocess. PluginProxyTool.Handle sends:
	//   {component: "tools", method: "handle", params: {tool: "<name>", arguments: {...}}}
	// The dispatcher extracts the tool name and forwards arguments to HandleRequest,
	// which already expects the action field inside arguments.
	r.Register("tools", "handle", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var inv struct {
			Tool      string          `json:"tool"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := jsonstrict.Decode(params, &inv, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.DefaultMaxBytes)); err != nil {
			return nil, bridgeError(fmt.Errorf("parse tool invocation: %w", err))
		}
		if inv.Tool == "" {
			return nil, &transport.ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: tool"}
		}
		if action := defaultActionForNoActionTool(inv.Tool); action != "" && !hasActionField(inv.Arguments) {
			var err error
			inv.Arguments, err = injectAction(action, inv.Arguments)
			if err != nil {
				return nil, bridgeError(err)
			}
		}
		result, err := p.HandleRequest(ctx, inv.Tool, inv.Arguments)
		if err != nil {
			return nil, bridgeError(err)
		}
		return result, nil
	})

	components := make([]string, 0, len(tools))
	for name := range tools {
		components = append(components, name)
	}
	sort.Strings(components)
	return components
}

func embeddedToolCatalog() map[string][]string {
	return map[string][]string{
		"projects": {
			"list", "get", "create", "update", "delete",
		},
		"tasks": {
			"list", "get", "create", "update", "delete", "claim", "release",
			"log_progress", "complete", "list_work_logs", "list_status_history", "list_gate_evaluations", "list_queue", "add_dep", "remove_dep",
			"list_deps", "batch", "list_escalations", "resolve_escalation", "unlock_legacy_completion_lock",
		},
		"releases": {
			"list", "get", "create", "update", "delete", "archive", "unarchive",
			"add_dep", "remove_dep", "list_deps", "review", "suggest", "review_train",
		},
		"epics": {
			"list", "get", "create", "update", "delete",
		},
		"journeys": {
			"list", "get", "create", "update", "delete",
		},
		"designs": {
			"list", "get", "get_by_task", "create", "store", "update", "delete", "review", "status",
		},
		"decisions": {
			"list", "get", "create", "search", "request", "await", "answer", "cancel",
		},
		"knowledge": {
			"decide", "get", "search", "relate", "context", "history",
		},
		"code": {
			"review", "status", "attest", "attest_task",
		},
		"doc-regions": {
			"list", "verify", "sync",
		},
		daemonproto.ComponentDaemon: {
			daemonproto.MethodEnqueue,
		},
	}
}

// registryStorageAdapter adapts the pluginserver Registry to the
// embeddedstorage.StorageRegistrar interface so that
// RegisterBuiltinStorageOnRegistrar can register handlers directly on the
// registry without going through the Plugin's handler dispatch.
type registryStorageAdapter struct {
	r *Registry
}

func (a *registryStorageAdapter) RegisterHandler(component, method string, fn embeddedstorage.HandlerFunc) error {
	a.r.Register(component, method, MethodHandler(fn))
	return nil
}

// RegisterStorageHandlers registers the weft-local storage component handlers
// on the given Registry, backed by the Plugin's underlying storage.Store.
//
// After the embedded in-process transport was removed, the stdio subprocess
// must serve storage protocol requests (component="storage", method=list|get|...).
// This function wires the same handlers as the embedded path (RegisterBuiltinStorage)
// but through the stdio server's Registry instead of an EmbeddedTransport.
//
// Returns the sorted list of components registered (always ["storage"]).
// A construction or registration failure is returned as an error so the plugin
// process exits cleanly at boot (cmd/weft-local/main.go) instead of panicking
// from a subprocess.
func RegisterStorageHandlers(r *Registry, p *weftlocal.Plugin) ([]string, error) {
	adapter := &registryStorageAdapter{r: r}
	store := p.Store()
	p.SetReleaseTransitionGate(func(ctx context.Context, releaseID, from, to string, intent service.ReleaseTransitionIntent) error {
		return embeddedstorage.RunReleaseTransitionGate(ctx, store, releaseID, from, to, intent)
	})
	p.SetReleaseDeferralUpdate(func(ctx context.Context, id string, update model.UpdateRelease, intent service.ReleaseTransitionIntent) (*model.Release, error) {
		return embeddedstorage.UpdateReleaseWithDeferrals(ctx, store, id, update, intent)
	})

	if err := embeddedstorage.RegisterBuiltinStorageOnRegistrar(adapter, store); err != nil {
		return nil, fmt.Errorf("RegisterStorageHandlers: %w", err)
	}
	registerLegacyStoreMigration(r, p)
	registerLandAdmission(r, p)
	r.Register("storage", public.MethodValidateTaskWorkflow, bridgeHandlerErrors(validateTaskWorkflow))
	landSettlement{plugin: p}.register(r)
	return []string{"storage"}, nil
}

// bridgeHandlerErrors wraps a MethodHandler so every error it returns passes
// through bridgeError. Handlers registered directly on the Registry (rather
// than through RegisterPluginHandlers) must use this to keep structured
// ProtocolError codes from collapsing to INTERNAL at the wire.
func bridgeHandlerErrors(handler MethodHandler) MethodHandler {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		result, err := handler(ctx, params)
		if err != nil {
			return nil, bridgeError(err)
		}
		return result, nil
	}
}

// bridgeError surfaces a handler error to the transport layer. A
// *ProtocolError anywhere in the chain (weftlocal.ProtocolError is an alias
// for transport.ProtocolError) is returned AS-IS so every field — including
// the optional Details map — survives the bridge. Anything else passes
// through unchanged for the server's generic INTERNAL mapping.
func bridgeError(err error) error {
	var protocolErr *transport.ProtocolError
	if errors.As(err, &protocolErr) {
		return protocolErr
	}
	var strict *jsonstrict.Error
	if errors.As(err, &strict) {
		return &transport.ProtocolError{Code: "INVALID_PARAMS", Message: strict.Error(), Details: map[string]any{"error_kind": "strict_json_upgrade_required", "rule": strict.Rule}}
	}
	return err
}

// injectAction merges {"action": method} into params. The bridge is
// authoritative: it always writes the transport method as "action" so the
// existing Plugin.HandleRequest handlers see the expected envelope regardless
// of what the caller sent. Nil/null params become an empty object. Other
// inputs are validated before rewriting; malformed or ambiguous bytes refuse.
func injectAction(method string, params json.RawMessage) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	// Accept nil, null, or empty params as an empty object.
	if len(params) == 0 || string(params) == "null" {
		m = make(map[string]json.RawMessage)
	} else {
		var err error
		m, err = jsonstrict.Object(params, []string{"action"}, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.DefaultMaxBytes))
		if err != nil {
			return nil, err
		}
	}

	// Always set action — the bridge is authoritative on method routing.
	actionBytes, _ := json.Marshal(method)
	m["action"] = actionBytes
	result, _ := json.Marshal(m)
	return result, nil
}

func hasActionField(params json.RawMessage) bool {
	var m map[string]json.RawMessage
	var err error
	m, err = jsonstrict.Object(params, []string{"action"}, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.DefaultMaxBytes))
	if err != nil {
		return false
	}
	_, ok := m["action"]
	return ok
}

func defaultActionForNoActionTool(tool string) string {
	switch tool {
	case "export", "import":
		return tool
	default:
		return ""
	}
}
