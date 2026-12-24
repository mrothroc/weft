package plugin

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/capability"
)

// ComponentRouter routes requests to the correct active plugin based on component type.
// When multiple plugins provide the same component, project-local plugins take priority.
//
// Nil-router contract: every exported method is safe on a nil *ComponentRouter
// and on a router whose manager is nil. Such a router has no providers and no
// pinned bindings: Has* predicates and capability/declaration queries report
// absent (false, or empty zero values), Manager returns nil, Binding returns a
// zero binding for the requested component, WatchBindingChanges is a no-op,
// ValidateBindings succeeds because there is nothing to validate, and every
// Route* method fails closed with the normal MissingCapability error rather
// than panicking. Validation that requires an owner (ValidateTaskWorkflow,
// AdhocAuthorityCall) likewise fails closed; StorageProviderProcess returns its
// zero snapshot.
type ComponentRouter struct {
	releaseBindingListener func()
	mu                     sync.RWMutex
	manager                *PluginManager
	pinned                 map[string]ComponentBinding
	validate               func(string) error
}

// NewComponentRouter creates a ComponentRouter backed by a PluginManager.
func NewComponentRouter(manager *PluginManager) *ComponentRouter {
	return &ComponentRouter{manager: manager}
}

// RouteComponent routes a request to the active plugin providing component.
func (r *ComponentRouter) RouteComponent(ctx context.Context, component string, req *Request) (*Response, error) {
	if component == "" {
		return nil, fmt.Errorf("component name is required")
	}
	if r == nil || r.manager == nil {
		return nil, noActiveComponentProvider(component)
	}
	return r.route(ctx, component, req)
}

// HasComponentProvider returns true if any active plugin provides component.
func (r *ComponentRouter) HasComponentProvider(component string) bool {
	if r == nil || r.manager == nil || component == "" {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.findProvider(component) != nil
}

// ComponentForCapability returns the name of the active component that
// advertises the given capability (matched against CapabilityDecl.Name), and
// true. When no active plugin owns an enabled component declaring that
// capability, it returns "", false.
//
// This lets callers route to a provider generically by the capability contract
// it advertises rather than by a hardcoded component or plugin name — the core
// stays agnostic about which plugin fulfils the capability. Only a component
// this plugin actively owns (per the authoritative ownership map) is selected,
// so a superseded declaration is never chosen.
//
// Selection resolves by plugin source precedence through the same ordering the
// capability Registry uses (capability.Precedes): project-local > installed/user
// > embedded > bundled, and equal ranks tie-break by ascending plugin id, then
// component name. The winner is therefore independent of ActivePlugins() map
// iteration order and always agrees with the capability registry; a shared
// capability never resolves to a lower-precedence provider just because it was
// encountered first.
func (r *ComponentRouter) ComponentForCapability(capabilityName string) (string, bool) {
	if r == nil || r.manager == nil || capabilityName == "" {
		return "", false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()

	pm := r.manager
	pm.mu.Lock()
	snapshot, ready, conflict := pm.runtimeContext, pm.publicationOwnershipReady, pm.capabilityErr
	pm.mu.Unlock()
	if conflict != nil {
		return "", false
	}
	if ready && snapshot != nil {
		providers := snapshot.providers[capabilityName]
		if len(providers) == 0 {
			return "", false
		}
		return providers[0].Component, true
	}
	// Legacy managers and ordinary activation warnings lack an admitted snapshot.
	var best capability.Capability
	found := false
	for _, mp := range r.manager.ActivePlugins() {
		if mp == nil || mp.Discovered.Manifest == nil {
			continue
		}
		candidate := capability.Capability{
			Source:     mp.Discovered.Manifest.Name,
			SourceRank: pluginSourceRank(mp.Discovered.Source),
		}
		for _, name := range mp.Discovered.Manifest.Components.Names() {
			comp := mp.Discovered.Manifest.Components.Get(name)
			if comp == nil || !comp.Enabled {
				continue
			}
			if !componentDeclaresCapability(comp, capabilityName) {
				continue
			}
			// Only select a component this plugin actively owns, so a
			// superseded or inactive declaration never wins.
			if r.findProvider(name) != mp {
				continue
			}
			candidate.Component = name
			if !found || capability.Precedes(candidate, best) {
				best = candidate
				found = true
			}
		}
	}
	if !found {
		return "", false
	}
	return best.Component, true
}

// componentDeclaresCapability reports whether comp declares a capability with
// the given name.
func componentDeclaresCapability(comp *Component, capabilityName string) bool {
	for _, decl := range comp.Capabilities {
		if decl.Name == capabilityName {
			return true
		}
	}
	return false
}

// RouteReview routes a cloud-review request to the active plugin providing
// the review component. This is the plugin-transport component for cloud
// reviews (plan-review, code-review, design-review). It is distinct from the
// local-SDLC "gates" activation signal used by embedded plugins.
func (r *ComponentRouter) RouteReview(ctx context.Context, req *Request) (*Response, error) {
	return r.RouteComponent(ctx, "review", req)
}

// RouteResource routes a resource request to the active plugin providing resources.
func (r *ComponentRouter) RouteResource(ctx context.Context, req *Request) (*Response, error) {
	return r.RouteComponent(ctx, "resources", req)
}

// RouteStorage routes a storage request to the active plugin providing storage.
func (r *ComponentRouter) RouteStorage(ctx context.Context, req *Request) (*Response, error) {
	return r.RouteComponent(ctx, "storage", req)
}

// HasReviewProvider returns true if any active plugin provides the review component.
// The review component is the plugin-transport handler for cloud reviews, distinct
// from the local-SDLC "gates" activation signal.
func (r *ComponentRouter) HasReviewProvider() bool {
	return r.HasComponentProvider("review")
}

// ReviewGateForType returns the active review provider's gate name for a
// generic review type such as "code" or "plan". Gate vocabularies are owned by
// plugins, so callers should prefer this manifest-driven lookup over embedding
// a gate name. When a legacy provider omits handles_gate_types, the returned
// fallback preserves the pre-manifest "<type>-review" convention and ok=false
// tells the caller it was not explicitly declared.
func (r *ComponentRouter) ReviewGateForType(reviewType string) (gateName string, ok bool) {
	if r == nil || r.manager == nil {
		return "", false
	}
	reviewType = strings.TrimSpace(reviewType)
	if reviewType == "" {
		return "", false
	}

	r.mu.RLock()
	defer r.mu.RUnlock()

	mp := r.findProvider("review")
	if mp == nil {
		return "", false
	}
	if mp.Discovered.Manifest != nil {
		if gateName, ok := matchReviewGateType(mp.Discovered.Manifest.GateTypes(), reviewType); ok {
			return gateName, true
		}
	}
	return reviewType + "-review", false
}

func matchReviewGateType(gateTypes []string, reviewType string) (string, bool) {
	token := normalizeReviewGateToken(reviewType)
	if token == "" {
		return "", false
	}
	want := token + "review"
	for _, gateType := range gateTypes {
		normalized := normalizeReviewGateToken(gateType)
		if normalized == token || normalized == want {
			return gateType, true
		}
	}
	return "", false
}

func normalizeReviewGateToken(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// HasResourceProvider returns true if any active plugin provides the resources component.
func (r *ComponentRouter) HasResourceProvider() bool {
	return r.HasComponentProvider("resources")
}

// HasStorageProvider returns true if any active plugin provides the storage component.
func (r *ComponentRouter) HasStorageProvider() bool {
	return r.HasComponentProvider("storage")
}

// StorageProviderTransport returns the transport ("stdio", "http", …) of the
// active storage provider, or "" when no provider is active or its manifest is
// unavailable. Callers use this to decide whether a synchronous boot-time
// readiness probe is appropriate: a local stdio backend opens an on-disk store
// synchronously (probe-worthy), whereas an http/remote backend's reachability is
// transient and must not gate boot.
func (r *ComponentRouter) StorageProviderTransport() string {
	if r == nil || r.manager == nil {
		return ""
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	mp := r.findProvider("storage")
	if mp == nil || mp.Discovered.Manifest == nil {
		return ""
	}
	return mp.Discovered.Manifest.Transport
}

// StorageProviderConsumesLocalStore reports whether the active storage provider
// honors local-store selection and the file absence guard. Missing providers or manifests
// default to false.
func (r *ComponentRouter) StorageProviderConsumesLocalStore() bool {
	if r == nil || r.manager == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	mp := r.findProvider("storage")
	if mp == nil || mp.Discovered.Manifest == nil {
		return false
	}
	return mp.Discovered.Manifest.ConsumesLocalStore
}

// StorageProviderName identifies the selected storage owner in actionable errors.
// Resolve through the same ownership map as routing, never discovery order.
func (r *ComponentRouter) StorageProviderName() string {
	if r == nil || r.manager == nil {
		return ""
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	mp := r.findProvider("storage")
	if mp == nil || mp.Discovered.Manifest == nil {
		return ""
	}
	return mp.Discovered.Manifest.Name
}

// DaemonProviderName identifies the selected daemon owner in actionable errors.
// Resolved through the same ownership map as routing, never discovery order.
// Returns "" when nothing provides the daemon component; callers render that as
// "none configured" rather than inventing a name.
func (r *ComponentRouter) DaemonProviderName() string {
	if r == nil || r.manager == nil {
		return ""
	}
	if b, ok := r.pinned["daemon"]; ok {
		return b.Owner
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	mp := r.findProvider("daemon")
	if mp == nil || mp.Discovered.Manifest == nil {
		return ""
	}
	return mp.Discovered.Manifest.Name
}

// DaemonQueueReadHint returns opaque presentation text supplied by the active
// daemon owner. It is not a command or a capability declaration; never parse or
// execute it, and never consult a superseded provider for a fallback hint.
func (r *ComponentRouter) DaemonQueueReadHint() string {
	if r == nil || r.manager == nil {
		return ""
	}
	if b, ok := r.pinned["daemon"]; ok {
		if !b.active {
			return ""
		}
		return b.QueueReadHint
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	mp := r.findProvider("daemon")
	if mp == nil || mp.Discovered.Manifest == nil {
		return ""
	}
	component := mp.Discovered.Manifest.Components.Get("daemon")
	if component == nil {
		return ""
	}
	hint, ok := component.Config["queue_read_hint"].(string)
	if !ok || strings.TrimSpace(hint) == "" {
		return ""
	}
	return hint
}

// RouteQuest routes a quest request to the active plugin providing quest.
func (r *ComponentRouter) RouteQuest(ctx context.Context, req *Request) (*Response, error) {
	return r.RouteComponent(ctx, "quest", req)
}

// HasQuestProvider returns true if any active plugin provides the quest component.
func (r *ComponentRouter) HasQuestProvider() bool {
	return r.HasComponentProvider("quest")
}

// RouteWorkspace routes a workspace request to the active plugin providing workspace.
func (r *ComponentRouter) RouteWorkspace(ctx context.Context, req *Request) (*Response, error) {
	return r.RouteComponent(ctx, "workspace", req)
}

// HasWorkspaceProvider returns true if any active plugin provides the workspace component.
func (r *ComponentRouter) HasWorkspaceProvider() bool {
	return r.HasComponentProvider("workspace")
}

// RouteEscalation routes an escalation notification to the active plugin providing escalations.
func (r *ComponentRouter) RouteEscalation(ctx context.Context, req *Request) (*Response, error) {
	return r.RouteComponent(ctx, "escalations", req)
}

// HasEscalationProvider returns true if any active plugin provides the escalations component.
func (r *ComponentRouter) HasEscalationProvider() bool {
	return r.HasComponentProvider("escalations")
}

// RouteMeta routes a meta request to the active plugin providing meta.
func (r *ComponentRouter) RouteMeta(ctx context.Context, req *Request) (*Response, error) {
	return r.RouteComponent(ctx, "meta", req)
}

// HasMetaProvider returns true if any active plugin provides the meta component.
func (r *ComponentRouter) HasMetaProvider() bool {
	return r.HasComponentProvider("meta")
}

// RouteEntity routes an entity request to the active plugin providing the
// entities component. The component owns one or more entity kinds per the
// core/entity contract; the actual provider-side dispatch (per-kind
// fan-out) is the registry's responsibility, not the router's.
//
// Mirror of core/plugin.ComponentRouter.RouteEntity (added for the
// entity-service extraction). Later ported into internal/plugin to
// close the parity drift, guarded by
// TestComponentRouterParity_RoutesMirroredAcrossVariants.
func (r *ComponentRouter) RouteEntity(ctx context.Context, req *Request) (*Response, error) {
	return r.RouteComponent(ctx, "entities", req)
}

// HasEntityProvider returns true if any active plugin provides the
// entities component. Mirror of core/plugin.ComponentRouter.HasEntityProvider;
// see RouteEntity for the history note.
func (r *ComponentRouter) HasEntityProvider() bool {
	return r.HasComponentProvider("entities")
}

// RouteAuth routes an auth request to the active plugin providing auth.
func (r *ComponentRouter) RouteAuth(ctx context.Context, req *Request) (*Response, error) {
	return r.RouteComponent(ctx, "auth", req)
}

// HasAuthProvider returns true if any active plugin provides the auth component.
func (r *ComponentRouter) HasAuthProvider() bool {
	return r.HasComponentProvider("auth")
}

// RouteDaemon routes a daemon capability request to the active plugin providing daemon.
func (r *ComponentRouter) RouteDaemon(ctx context.Context, req *Request) (*Response, error) {
	return r.RouteComponent(ctx, "daemon", req)
}

// HasDaemonProvider returns true if any active plugin provides the daemon component.
func (r *ComponentRouter) HasDaemonProvider() bool {
	return r.HasComponentProvider("daemon")
}

func (r *ComponentRouter) route(ctx context.Context, component string, req *Request) (*Response, error) {
	if component == "review" && req.Method == "evaluate" {
		binding, err := r.reviewEvaluationBinding()
		if err != nil {
			return nil, err
		}
		return r.routeReviewEvaluation(ctx, req, nil, binding)
	}
	return r.routeInvocation(ctx, component, req, nil)
}

type gateInvocation struct {
	name   string
	reader transport.GateCredentialReader
}

func (r *ComponentRouter) routeGate(ctx context.Context, name string, req *Request, reader transport.GateCredentialReader) (*Response, error) {
	if r == nil || r.manager == nil {
		component := "gates"
		if req != nil && req.Component != "" {
			component = req.Component
		}
		return nil, noActiveComponentProvider(component)
	}
	invocation := &gateInvocation{name: name, reader: reader}
	if req.Component == "review" {
		binding, err := r.reviewEvaluationBinding()
		if err != nil {
			return nil, err
		}
		return r.routeReviewEvaluation(ctx, req, invocation, binding)
	}
	return r.routeInvocation(ctx, req.Component, req, invocation)
}

func (r *ComponentRouter) routeInvocation(ctx context.Context, component string, req *Request, gate *gateInvocation) (*Response, error) {
	if r == nil || r.manager == nil {
		return nil, noActiveComponentProvider(component)
	}
	if binding, ok := r.pinned[component]; ok {
		if err := r.ValidateBindings(component); err != nil {
			return nil, err
		}
		if !binding.active {
			return nil, noActiveComponentProvider(component)
		}
		transport, err := r.manager.admitBinding(binding)
		if err != nil {
			if guardErr := r.ValidateBindings(component); guardErr != nil {
				return nil, guardErr
			}
			return nil, err
		}
		validate := func() error {
			if err := r.ValidateBindings(component); err != nil {
				return err
			}
			_, err := r.manager.admitBinding(binding)
			if err != nil {
				if guardErr := r.ValidateBindings(component); guardErr != nil {
					return guardErr
				}
			}
			return err
		}
		ctx = withGateBudget(ctx, req, gate, binding.gateLimits)
		return r.sendBoundInvocation(ctx, component, req, gate, transport, binding.servingIdentity, binding.delegatedGateMethods, validate)
	}
	r.mu.RLock()
	mp := r.findProvider(component)
	if mp == nil {
		r.mu.RUnlock()
		return nil, noActiveComponentProvider(component)
	}
	target := mp.Transport
	identity := ServingIdentityFromDiscovered(mp.Discovered)
	methods := providerDelegatedGateMethods(mp, component)
	if gate != nil && component == "gates" {
		ctx = withGateBudget(ctx, req, gate, gateLimits(mp.Discovered.Manifest))
	}
	r.mu.RUnlock()
	validate := func() error {
		if err := r.ValidateBindings(component); err != nil {
			return err
		}
		r.mu.RLock()
		defer r.mu.RUnlock()
		current := r.findProvider(component)
		if current != mp || current.Transport != target || !maps.EqualFunc(methods, providerDelegatedGateMethods(current, component), slices.Equal) {
			return &ProtocolError{Code: "FORBIDDEN", Message: "gate provider binding changed"}
		}
		return nil
	}
	return r.sendBoundInvocation(ctx, component, req, gate, target, identity, methods, validate)
}

func (r *ComponentRouter) sendBoundInvocation(ctx context.Context, component string, req *Request, gate *gateInvocation, target Transport, identity ServingPluginIdentity, declarations map[string][]string, validate func() error) (*Response, error) {
	bound, err := r.manager.stampRuntimeContext(identity, target, component, req)
	if err != nil {
		if bindingErr := r.ValidateBindings(component); bindingErr != nil {
			return nil, bindingErr
		}
		return nil, err
	}
	return sendRoutedInvocation(ctx, component, bound, gate, target, declarations, validate)
}

func providerDelegatedGateMethods(mp *ManagedPlugin, component string) map[string][]string {
	if mp.Discovered.Manifest == nil {
		return nil
	}
	return snapshotDelegatedGateMethods(mp.Discovered.Manifest.Components.Get(component))
}

func snapshotDelegatedGateMethods(component *Component) map[string][]string {
	if component == nil || len(component.DelegatedGateMethods) == 0 {
		return nil
	}
	methods := make(map[string][]string, len(component.DelegatedGateMethods))
	for _, entry := range component.DelegatedGateMethods {
		methods[entry.Method] = slices.Clone(entry.Gates)
	}
	return methods
}

func sendRoutedInvocation(ctx context.Context, component string, req *Request, gate *gateInvocation, target Transport, declarations map[string][]string, validate func() error) (*Response, error) {
	gates := declarations[req.Method]
	if gate == nil {
		if len(gates) != 0 {
			return workerSessionUnavailable()
		}
		req.Component = component
		if component == "workspace" && req.Method == "upload" {
			switch target.(type) {
			case *StdioTransport, *RecoverableTransport:
				ctx = WithPrivateDiagnostics(ctx)
			}
		}
		return target.Send(ctx, req)
	}
	if gate.reader == nil && transport.GateCredentialRequired(ctx) {
		return workerSessionUnavailable()
	}
	bound := *req
	bound.Component = component
	if !slices.Contains(gates, gate.name) {
		if gate.reader != nil {
			credential, _, _, err := gate.reader(ctx)
			if err != nil {
				return nil, err
			}
			if err := refuseCredentialInGateFields(&bound, credential); err != nil {
				return nil, err
			}
		}
		return target.Send(ctx, &bound)
	}
	switch sender := target.(type) {
	case delegatedGateSender:
		if err := validate(); err != nil {
			return nil, err
		}
		// Review requests already passed the binding check in routeReviewEvaluation.
		if component != "review" {
			if err := validateDelegatedGateIdentity(gate.name, bound.Params); err != nil {
				return nil, err
			}
		}
		if gate.reader == nil {
			return target.Send(ctx, &bound)
		}
		return sender.sendDelegatedGate(ctx, &bound, gate.reader, validate)
	case *HTTPTransport:
		return nil, unsupportedHTTPTaskToken()
	default:
		return nil, &ProtocolError{Code: "FORBIDDEN", Message: "delegated gate credentials require stdio", Details: map[string]any{"error_kind": "task_token_transport_unsupported"}}
	}
}

func noActiveComponentProvider(component string) error {
	return MissingCapability(component, fmt.Sprintf("no active plugin provides component %q", component))
}

// findProvider returns the active plugin that owns the given component.
//
// The authoritative source is PluginManager.ownership (populated by
// Reconcile). When an owner is recorded, this is an O(1) map lookup and
// the result is treated as definitive: if the recorded owner is not active,
// findProvider returns nil rather than scanning for a substitute. Hiding an
// inactive-owner condition behind a fallback would mask the very class of
// silent-fallback bug this ownership model exists to eliminate.
//
// Only when the component has NO ownership entry (the manager has never run
// Reconcile against this component, e.g. unit-test plugins inserted directly
// into pm.plugins or legacy ActivateFromConfig paths) do we fall back to a
// source-rank scan. The fallback preserves the pre-ownership-map semantics
// for those paths without weakening the guarantee for components Reconcile
// owns.
func (r *ComponentRouter) findProvider(component string) *ManagedPlugin {
	if r == nil || r.manager == nil {
		return nil
	}
	if binding, ok := r.pinned[component]; ok {
		if !binding.active {
			return nil
		}
		return binding.provider
	}
	if owner, ok := r.manager.OwnerForComponent(component); ok {
		mp, exists := r.manager.GetPlugin(owner)
		if !exists || mp == nil || mp.State != StateActive {
			// Owner is recorded but not currently active. Refuse to route —
			// callers see a clean "no provider" signal rather than a stale
			// fallback choice.
			return nil
		}
		return mp
	}

	// Fallback: source-rank scan for callers that have not gone through
	// Reconcile. Used by tests that hand-insert plugins into pm.plugins
	// and by legacy ActivateFromConfig daemon/cli paths.
	active := r.manager.ActivePlugins()

	// First pass: prefer project-local plugins.
	for _, mp := range active {
		if mp.ActiveComps[component] && mp.Discovered.Source == SourceProject {
			return mp
		}
	}

	// Second pass: prefer user-installed plugins over embedded.
	for _, mp := range active {
		if mp.ActiveComps[component] && (mp.Discovered.Source == SourceUser || mp.Discovered.Source == SourceInstalled) {
			return mp
		}
	}

	// Third pass: fall back to embedded.
	for _, mp := range active {
		if mp.ActiveComps[component] {
			return mp
		}
	}

	return nil
}
