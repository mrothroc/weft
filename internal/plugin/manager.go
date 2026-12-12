package plugin

import "sync"

// PluginState represents the current state of a loaded plugin.
type PluginState string

const (
	StateLoaded   PluginState = "loaded"
	StateActive   PluginState = "active"
	StateInactive PluginState = "inactive"
	StateFailed   PluginState = "failed"
)

// ManagedPlugin tracks a loaded plugin and its runtime state.
//
// ActiveComps is the legacy per-plugin view of which components were
// activated for this plugin. The AUTHORITATIVE source of "who owns each
// component" is PluginManager.ownership; ComponentRouter and any new code
// should consult PluginManager.OwnerForComponent rather than scanning
// ActiveComps.
//
// Reconcile converges ActiveComps with the ownership map: every active loser
// gets ActiveComps[component]=false in the same reconcile pass that publishes
// the new ownership. Code that reads ActiveComps directly therefore agrees
// with OwnerForComponent after every Reconcile pass. New code should still
// prefer OwnerForComponent — it is O(1) and authoritative; ActiveComps is
// kept for the embedded auto-activation path (LoadEmbedded sets it before
// Reconcile runs) and backward-compatible storage observability.
type ManagedPlugin struct {
	adhocLaunch     *adhocLaunchSigner
	bindingRevision uint64 // incremented before a selected transport is torn down
	Discovered      DiscoveredPlugin
	Transport       Transport
	State           PluginState
	Error           error
	ActiveComps     map[string]bool // which components are activated (derived; see PluginManager.ownership)
}

// StorageListener is called when the storage component is activated or deactivated.
// The active parameter is true when a storage provider becomes available, false
// when it is removed.
type StorageListener func(active bool)

// PluginManager manages the lifecycle of all plugins.
//
// PluginManager owns the authoritative component-ownership map. At most one
// plugin owns each declared component; ComponentRouter consults the map for
// O(1) routing. Use Reconcile(snapshot) to (re)compute ownership when
// configuration changes (mode flip, login/logout, plugin install).
type PluginManager struct {
	// daemonRoutingMu serializes creation of the one daemon binding scope shared
	// by this manager's App or CLI loader. It is separate from mu because scope
	// creation reads ownership and registers its listener through manager APIs.
	daemonRoutingMu    sync.Mutex
	daemonRouter       *ComponentRouter
	mu                 sync.Mutex
	plugins            map[string]*ManagedPlugin
	storageListeners   map[uint64]StorageListener
	ownershipListeners map[uint64]OwnershipListener
	nextListenerID     uint64

	// reconcileMu serializes full Reconcile passes on this manager. It is a
	// separate lock from mu because Reconcile must release mu while running
	// side-effecting Activate / DeactivateComponents calls (those acquire mu
	// themselves). Without it, two overlapping Reconcile invocations could
	// compute inconsistent diffs — one publishing ownership while the other is
	// still transitioning components. Per-instance, so Reconcile on one
	// manager never blocks another.
	reconcileMu sync.Mutex

	// ownership is the authoritative component → owning plugin map.
	// Populated by Reconcile; read by ComponentRouter and OwnerForComponent.
	// An entry is absent when no plugin owns the component.
	ownership map[string]string
	// Publication requires a reconciled view after load and during owner changes.
	publicationOwnershipReady bool
	runtimeContext            *runtimeContextSnapshot
	capabilityErr             error // cleared only by a clean reconcile
}

// NewPluginManager creates an empty PluginManager.
func NewPluginManager() *PluginManager {
	return &PluginManager{
		plugins:            make(map[string]*ManagedPlugin),
		storageListeners:   make(map[uint64]StorageListener),
		ownershipListeners: make(map[uint64]OwnershipListener),
		ownership:          make(map[string]string),
	}
}

// GetPlugin returns the managed plugin by name.
func (pm *PluginManager) GetPlugin(name string) (*ManagedPlugin, bool) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	mp, ok := pm.plugins[name]
	return mp, ok
}

// InsertTestPlugin adds a pre-configured ManagedPlugin for testing purposes.
// This bypasses normal Load + Activate flow and inserts the plugin directly.
func (pm *PluginManager) InsertTestPlugin(name string, mp *ManagedPlugin) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.plugins[name] = mp
}

// ActiveComponentsFor returns the set of active components for a plugin.
// Returns nil if the plugin is not loaded.
func (pm *PluginManager) ActiveComponentsFor(pluginName string) map[string]bool {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	mp, ok := pm.plugins[pluginName]
	if !ok {
		return nil
	}
	result := make(map[string]bool, len(mp.ActiveComps))
	for k, v := range mp.ActiveComps {
		result[k] = v
	}
	return result
}

// AllPlugins returns all loaded plugins regardless of state.
func (pm *PluginManager) AllPlugins() []*ManagedPlugin {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	result := make([]*ManagedPlugin, 0, len(pm.plugins))
	for _, mp := range pm.plugins {
		result = append(result, mp)
	}
	return result
}

// ActivePlugins returns all active plugins.
func (pm *PluginManager) ActivePlugins() []*ManagedPlugin {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	var result []*ManagedPlugin
	for _, mp := range pm.plugins {
		if mp != nil && mp.State == StateActive {
			result = append(result, mp)
		}
	}
	return result
}
