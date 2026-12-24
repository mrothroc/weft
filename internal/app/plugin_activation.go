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
		joined := errors.Join(err, reg.ReplaceNamespace("manifest", nil))
		slog.Error("capability snapshot refused", "error", joined)
		return joined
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

// registerManifestCapabilitiesOnLogin republishes the manifest capabilities
// after a successful login and logs a refusal before returning it to the auth
// callback. The error is returned so the login result tells the operator the
// refresh failed rather than reporting a stale catalog as current.
func registerManifestCapabilitiesOnLogin(pm *plugin.PluginManager, reg *capability.Registry, refresh func()) error {
	err := registerManifestCapabilitiesByOwnership(pm, reg)
	if err != nil {
		slog.Error("capability registration refused after login", "error", err)
	}
	if refresh != nil {
		refresh()
	}
	return err
}

// registerManifestCapabilitiesOnOwnershipChange republishes the manifest
// capabilities on an ownership flip. Ownership listeners cannot return an
// error, so a refusal is logged at ERROR with the error text (which identifies
// the plugin and capability) and the tool refresh still runs.
func registerManifestCapabilitiesOnOwnershipChange(pm *plugin.PluginManager, reg *capability.Registry, refresh func()) {
	if err := registerManifestCapabilitiesByOwnership(pm, reg); err != nil {
		slog.Error("capability registration refused after ownership change", "error", err)
	}
	if refresh != nil {
		refresh()
	}
}
