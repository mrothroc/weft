package app

import (
	"fmt"
	"log/slog"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin"
)

// registerOwnershipFlipListener wires a PluginManager listener that drops
// tool handler registrations belonging to the loser whenever a Reconcile
// pass flips component ownership. ToolsHandler.UnregisterOwner is owner-
// scoped, so calling it for the loser removes ONLY the loser's contributions
// — the new owner's bundle.tools[] entries (registered through the proxy
// path during init) remain intact.
//
// Hot-reload support: the MCP catalog refresh re-publishes the new tool list
// to the connected client, so the operator sees the cloud tools the moment
// login completes.
func registerOwnershipFlipListener(pm *plugin.PluginManager, toolsHandler *plugin.ToolsHandler) func() {
	if pm == nil || toolsHandler == nil {
		return func() {}
	}
	return pm.OnOwnershipChange(func(changes []plugin.OwnershipChange) {
		// Track losers: a plugin is a loser when SOME change names it as
		// OldOwner and another change names a different NewOwner for the
		// same component. We unregister tools owned by every distinct
		// loser so any tool the loser previously contributed disappears
		// from ToolsHandler. The MCP server's tool catalog refresh
		// then republishes the new visible set.
		seen := make(map[string]bool)
		for _, ch := range changes {
			if ch.OldOwner == "" || ch.OldOwner == ch.NewOwner {
				continue
			}
			if seen[ch.OldOwner] {
				continue
			}
			seen[ch.OldOwner] = true
			removed := toolsHandler.UnregisterOwner(ch.OldOwner)
			if len(removed) > 0 {
				slog.Info("dropped tool registrations on ownership flip",
					"loser", ch.OldOwner,
					"tools", removed,
				)
			}
		}
	})
}

// activateByManifest reconciles plugin component ownership against the
// supplied config snapshot via PluginManager.Reconcile, then registers
// manifest-declared capabilities for whichever plugin won each component.
//
// Reconcile already enforces single-owner-per-component semantics: when two
// plugins both declare a component matching the snapshot, only the
// higher-precedence plugin is activated. Capability registration follows the
// same precedence by walking the resolved ownership map and registering
// capabilities only on winning components.
func activateByManifest(pm *plugin.PluginManager, cfg coreplugin.ConfigSnapshot, reg *capability.Registry) error {
	if pm == nil {
		return nil
	}
	if _, err := pm.Reconcile(cfg); err != nil {
		return err
	}
	return registerManifestCapabilitiesByOwnership(pm, reg)
}

// registerManifestCapabilitiesByOwnership walks the current ownership map
// and registers manifest-declared capabilities for whichever plugin
// currently owns each component. Atomic snapshot replacement removes stale
// declarations and preserves independent direct registrations after each pass.
//
// Used by both startup (via activateByManifest) and the hot-reload listener
// so flipping mode picks up the new owner's capabilities without an MCP
// reconnect.
func registerManifestCapabilitiesByOwnership(pm *plugin.PluginManager, reg *capability.Registry) error {
	if pm == nil || reg == nil {
		return nil
	}
	ownership := pm.OwnershipSnapshot()
	snapshot := capability.New()
	for _, mp := range pm.AllPlugins() {
		if mp == nil || mp.Discovered.Manifest == nil || mp.State == plugin.StateFailed {
			continue
		}
		name := mp.Discovered.Manifest.Name
		var winning []manifestActivationComponent
		for _, candidate := range manifestActivationComponents(mp.Discovered.Manifest.Components) {
			if candidate.component == nil || !candidate.component.Enabled {
				continue
			}
			if ownership[candidate.name] != name {
				continue
			}
			winning = append(winning, candidate)
		}
		if len(winning) == 0 {
			continue
		}
		if err := registerManifestCapabilities(name, winning, snapshot, mp.Discovered.Source); err != nil {
			slog.Error("capability declarations refused", "error", err)
			return err
		}
	}
	if err := reg.ReplaceNamespace("manifest", snapshot.Contributions()); err != nil {
		slog.Error("capability snapshot refused", "error", err)
		return err
	}
	return nil
}

type manifestActivationComponent struct {
	name      string
	component *plugin.Component
}

func manifestActivationComponents(components plugin.ComponentMap) []manifestActivationComponent {
	names := components.Names()
	out := make([]manifestActivationComponent, 0, len(names))
	for _, name := range names {
		out = append(out, manifestActivationComponent{
			name:      name,
			component: components.Get(name),
		})
	}
	return out
}

func registerManifestCapabilities(pluginName string, activeComponents []manifestActivationComponent, reg *capability.Registry, sources ...string) error {
	if reg == nil {
		return nil
	}
	seen := make(map[string]plugin.CapabilityDecl)
	for _, component := range activeComponents {
		for _, decl := range component.component.Capabilities {
			if decl.Name == "" {
				continue
			}
			key := component.name + "\x00" + decl.Name
			if old, ok := seen[key]; ok && old != decl {
				return fmt.Errorf("conflicting capability declaration %q from %q/%q", decl.Name, pluginName, component.name)
			}
			seen[key] = decl
		}
	}
	var caps []capability.Capability
	for _, component := range activeComponents {
		for _, decl := range component.component.Capabilities {
			if cap, ok := manifestCapability(pluginName, component.name, decl, sources...); ok {
				caps = append(caps, cap)
			}
		}
	}
	return reg.ReplaceNamespace("manifest:"+pluginName, caps)
}

func manifestCapability(pluginName, componentName string, decl plugin.CapabilityDecl, sources ...string) (capability.Capability, bool) {
	if decl.Name == "" {
		slog.Warn("skipping plugin capability with empty name", "plugin", pluginName, "component", componentName)
		return capability.Capability{}, false
	}
	trust, ok := capabilityTrust(decl.Trust)
	if !ok {
		slog.Warn("skipping plugin capability with unknown trust", "plugin", pluginName, "component", componentName, "capability", decl.Name, "trust", decl.Trust)
		return capability.Capability{}, false
	}
	source := ""
	if len(sources) > 0 {
		source = sources[0]
	}
	return capability.Capability{
		Name:      decl.Name,
		Component: componentName, DiscoverySource: source, SourceRank: plugin.PluginSourceRank(source),
		Category: decl.Category,
		Trust:    trust,
		Source:   pluginName,
		Label:    decl.Label,
	}, true
}

func capabilityTrust(value string) (capability.Trust, bool) {
	switch value {
	case "local":
		return capability.TrustLocal, true
	case "cloud":
		return capability.TrustCloud, true
	default:
		return 0, false
	}
}
