package plugin

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
)

// IsPinned reports whether routing already belongs to a captured binding scope.
func (r *ComponentRouter) IsPinned() bool {
	return r != nil && r.manager != nil && r.pinned != nil
}

// ResolveDaemonRouter creates one daemon routing scope per manager. App and CLI
// consumers may enter through different catalog routers but share the same pin.
func (pm *PluginManager) ResolveDaemonRouter(create func() (*ComponentRouter, error)) (*ComponentRouter, error) {
	pm.daemonRoutingMu.Lock()
	defer pm.daemonRoutingMu.Unlock()
	if pm.daemonRouter != nil {
		return pm.daemonRouter, pm.daemonRouter.ValidateBindings("daemon")
	}
	router, err := create()
	if err == nil {
		pm.daemonRouter = router
	}
	return router, err
}

// WatchBindingChanges replaces the listener retained by the owning manager scope.
func (r *ComponentRouter) WatchBindingChanges() {
	if r == nil || r.manager == nil {
		return
	}
	pm := r.manager
	release := pm.OnOwnershipChange(func(_ []OwnershipChange) {
		_ = r.ValidateBindings("refresh")
	})
	// ResolveDaemonRouter's factory may call this with daemonRoutingMu held.
	// Protect the release field with pm.mu and unregister only after unlocking:
	// the unregister function also takes pm.mu.
	pm.mu.Lock()
	prior := r.releaseBindingListener
	r.releaseBindingListener = release
	pm.mu.Unlock()
	if prior != nil {
		prior()
	}
}

func (pm *PluginManager) closeDaemonRouting() {
	pm.daemonRoutingMu.Lock()
	defer pm.daemonRoutingMu.Unlock()
	pm.mu.Lock()
	var release func()
	if pm.daemonRouter != nil {
		release = pm.daemonRouter.releaseBindingListener
		pm.daemonRouter.releaseBindingListener = nil
	}
	pm.daemonRouter = nil
	pm.mu.Unlock()
	if release != nil {
		release()
	}
}

// ComponentBinding is an immutable admission snapshot. The manager owns ranking;
// consumers decide how to handle a changed binding.
type ComponentBinding struct {
	gateLimits           map[string]gateLimit
	servingIdentity      ServingPluginIdentity
	declarationError     string
	delegatedGateMethods map[string][]string
	reviewKinds          map[string]string
	reviewKindsError     error
	Component            string
	Owner                string
	Preferred            string
	Source               string
	Dir                  string
	TransportKind        string
	Capabilities         []CapabilityDecl
	QueueReadHint        string
	provider             *ManagedPlugin
	transport            Transport
	revision             uint64
	declaration          string
	active               bool
}

// ComponentBindings reads selected and preferred declarations under one lock.
func (pm *PluginManager) ComponentBindings(components ...string) []ComponentBinding {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	return pm.componentBindingsLocked(components...)
}

func (pm *PluginManager) componentBindingsLocked(components ...string) []ComponentBinding {
	preferred := rankedOwnershipForComponents(pm.plugins, components, true)
	selected := rankedOwnershipForComponents(pm.plugins, components, false)
	out := make([]ComponentBinding, 0, len(components))
	for _, component := range components {
		owner, recorded := pm.ownership[component]
		if !recorded {
			owner = selected[component]
		}
		b := ComponentBinding{Component: component, Owner: owner, Preferred: preferred[component]}
		if mp := pm.plugins[owner]; mp != nil && mp.Discovered.Manifest != nil {
			b.provider, b.transport, b.revision = mp, mp.Transport, mp.bindingRevision
			b.servingIdentity = ServingIdentityFromDiscovered(mp.Discovered)
			if component == "gates" {
				b.gateLimits = gateLimits(mp.Discovered.Manifest)
			}
			b.Source, b.Dir, b.TransportKind = mp.Discovered.Source, mp.Discovered.Dir, mp.Discovered.Manifest.Transport
			b.active = mp.State == StateActive && mp.ActiveComps[component] && mp.Transport != nil
			if c := componentOf(mp.Discovered.Manifest.Components, component); c != nil {
				b.active = b.active && c.Enabled
				raw, err := json.Marshal(c)
				if err != nil {
					b.declarationError = err.Error()
				}
				b.declaration = string(raw)
				b.Capabilities = append([]CapabilityDecl(nil), c.Capabilities...)
				b.delegatedGateMethods = snapshotDelegatedGateMethods(c)
				if component == "review" {
					b.reviewKinds, b.reviewKindsError = reviewKindRules(c)
				}
				if hint, ok := c.Config["queue_read_hint"].(string); ok && strings.TrimSpace(hint) != "" {
					b.QueueReadHint = hint
				}
			}
		}
		out = append(out, b)
	}
	return out
}

// Validate refuses an unavailable owner or a higher-ranked failed declaration.
func (b ComponentBinding) Validate() error {
	if b.declarationError != "" {
		return fmt.Errorf("component %s owner %s declaration unavailable: %s", b.Component, b.Owner, b.declarationError)
	}
	if b.Preferred != "" && b.Preferred != b.Owner {
		return fmt.Errorf("component %s preferred owner %s unavailable; refusing fallback owner %s", b.Component, b.Preferred, b.Owner)
	}
	if b.Owner != "" && !b.active {
		return fmt.Errorf("component %s owner %s unavailable", b.Component, b.Owner)
	}
	return nil
}

// Same compares only this component's binding facts, not the global catalog.
func (b ComponentBinding) Same(next ComponentBinding) bool {
	return maps.Equal(b.gateLimits, next.gateLimits) && b.Owner == next.Owner && b.Preferred == next.Preferred && b.Source == next.Source && b.Dir == next.Dir && b.TransportKind == next.TransportKind && b.provider == next.provider && b.transport == next.transport && b.revision == next.revision && b.declaration == next.declaration && b.active == next.active && b.declarationError == next.declarationError
}

// NewPinnedComponentRouter preserves other routing surfaces while pinning these
// bindings. validate is called before admission, including absent bindings.
func NewPinnedComponentRouter(router *ComponentRouter, bindings []ComponentBinding, validate func(string) error) *ComponentRouter {
	if router == nil {
		return nil
	}
	if router.pinned != nil {
		return router
	}
	pins := make(map[string]ComponentBinding, len(bindings))
	for _, b := range bindings {
		pins[b.Component] = b
	}
	return &ComponentRouter{manager: router.manager, pinned: pins, validate: validate}
}

// Manager exposes the manager to the composition root, without routing by name.
func (r *ComponentRouter) Manager() *PluginManager {
	if r == nil {
		return nil
	}
	return r.manager
}

// Binding returns captured facts when pinned, current facts otherwise.
func (r *ComponentRouter) Binding(component string) ComponentBinding {
	if r == nil || r.manager == nil {
		return ComponentBinding{Component: component}
	}
	if b, ok := r.pinned[component]; ok {
		return b
	}
	return r.manager.ComponentBindings(component)[0]
}

// ValidateBindings allows local dependencies and cached views to share admission.
// Pinned scopes require a validator; unpinned catalog routers have no admission hook.
func (r *ComponentRouter) ValidateBindings(surface string) error {
	if r == nil || r.manager == nil {
		return nil
	}
	if r.validate == nil {
		if r.IsPinned() {
			return fmt.Errorf("pinned component router cannot validate %q: validator is unavailable", surface)
		}
		return nil
	}
	return r.validate(surface)
}

// bindingRefusedError marks a pinned component binding that changed or became
// unavailable between capture and admission. It is fresh per admission and
// carries no provider diagnostics beyond its fixed text.
type bindingRefusedError struct{ message string }

func (e *bindingRefusedError) Error() string { return e.message }

func (pm *PluginManager) admitBinding(b ComponentBinding) (Transport, error) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	current := pm.componentBindingsLocked(b.Component)[0]
	if !b.Same(current) {
		return nil, &bindingRefusedError{message: fmt.Sprintf("component %s binding changed", b.Component)}
	}
	mp := pm.plugins[b.Owner]
	owner, recorded := pm.ownership[b.Component]
	if mp == nil || mp != b.provider || mp.State != StateActive || !mp.ActiveComps[b.Component] || mp.bindingRevision != b.revision || mp.Transport != b.transport || (recorded && owner != b.Owner) {
		return nil, &bindingRefusedError{message: fmt.Sprintf("component %s binding is unavailable", b.Component)}
	}
	return b.transport, nil
}

// PreferredDeclaredPluginForComponent uses the same ordering as Reconcile,
// retaining failed candidates so credential admission cannot select fallback.
// Callers use it only before activation; runtime routing uses ComponentBindings.
func (pm *PluginManager) PreferredDeclaredPluginForComponent(component string) (*ManagedPlugin, bool) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	name := rankedOwnershipForComponents(pm.plugins, []string{component}, true)[component]
	mp, ok := pm.plugins[name]
	return mp, ok
}

// ChangeReason describes the factual change without deciding recovery policy.
func (b ComponentBinding) ChangeReason(next ComponentBinding) string {
	switch {
	case b.Owner != next.Owner:
		return "component owner changed"
	case b.Preferred != next.Preferred:
		return "preferred declaration changed"
	case b.Source != next.Source || b.Dir != next.Dir:
		return "provider source or path changed"
	case !maps.Equal(b.gateLimits, next.gateLimits) || b.declaration != next.declaration || b.TransportKind != next.TransportKind:
		return "provider declaration changed"
	case b.provider != next.provider || b.transport != next.transport || b.revision != next.revision:
		return "selected transport reloaded"
	default:
		return "provider availability changed"
	}
}
