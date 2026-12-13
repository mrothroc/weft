package app

import (
	"errors"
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
		if errors.Is(err, plugin.ErrCapabilityConflict) && reg != nil {
			return errors.Join(err, reg.ReplaceNamespace("manifest", nil))
		}
		return err
	}
	return registerManifestCapabilitiesByOwnership(pm, reg)
}

// registerManifestCapabilitiesByOwnership publishes the manager’s admitted
// manifest contributions to the application registry. Atomic snapshot replacement removes stale
// declarations and preserves independent direct registrations after each pass.
//
// Used by both startup (via activateByManifest) and the hot-reload listener
// so flipping mode picks up the new owner's capabilities without an MCP
// reconnect.
func registerManifestCapabilitiesByOwnership(pm *plugin.PluginManager, reg *capability.Registry) error {
	if pm == nil || reg == nil {
		return nil
	}
	contributions, ready, err := pm.ManifestCapabilitySnapshot()
	if err != nil {
		return errors.Join(err, reg.ReplaceNamespace("manifest", nil))
	}
	if !ready {
		return nil
	}
	if err := reg.ReplaceNamespace("manifest", contributions); err != nil {
		slog.Error("capability snapshot refused", "error", err)
		return err
	}
	return nil
}
