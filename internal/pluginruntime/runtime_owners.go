package pluginruntime

import "wefthq.dev/weft/internal/plugin"

// EligibleOwner returns the single non-disabled plugin name that owns ALL
// requiredComponents, or "" if none. It consults the authoritative
// OwnerForComponent map first (eligibleOwner) and falls back to scanning
// ActivePlugins (fallbackEligibleOwner) only when ownership has no entry
// for the components (e.g. embedded LoadEmbedded auto-activation before
// Reconcile, or InsertTestPlugin in tests).
//
// The nil-manager / empty-components guard is applied here (not only in
// eligibleOwner): fallbackEligibleOwner dereferences pm and treats an empty
// requiredComponents list as a vacuous match, so the guard both prevents a
// nil-pm panic and preserves the "" result for degenerate inputs.
func EligibleOwner(pm *plugin.PluginManager, disabled map[string]struct{}, requiredComponents []string) string {
	if pm == nil || len(requiredComponents) == 0 {
		return ""
	}
	owner := eligibleOwner(pm, disabled, requiredComponents)
	if owner == "" {
		owner = fallbackEligibleOwner(pm, disabled, requiredComponents)
	}
	return owner
}

// eligibleOwner returns the single plugin name that owns ALL required
// components according to the PluginManager.ownership map (the
// authoritative source — see internal/plugin/manager.go). When the required
// components are owned by different plugins, or when at least one component
// is unowned, eligibleOwner returns "" — no plugin is eligible to run the
// host-side initializer.
//
// This function consults OwnerForComponent instead of scanning ActiveComps
// directly. The substrate reconciler may not have torn down a loser's
// ActiveComps[component]=true flag (it only tears down the previous map
// owner), so a direct ActiveComps scan still leaks losers. Routing through
// OwnerForComponent reads the authoritative diff and ignores stale flags.
// Once every consumer (host services, CLI helpers) flips to
// OwnerForComponent, Reconcile can safely deactivate every active loser
// without breaking these callers.
func eligibleOwner(pm *plugin.PluginManager, disabled map[string]struct{}, requiredComponents []string) string {
	if pm == nil || len(requiredComponents) == 0 {
		return ""
	}
	owner := ""
	for _, comp := range requiredComponents {
		got, ok := pm.OwnerForComponent(comp)
		if !ok || got == "" {
			return ""
		}
		if owner == "" {
			owner = got
		} else if owner != got {
			// Required components are split across plugins — no single
			// plugin can supply the host-side initializer for this set.
			return ""
		}
	}
	if owner == "" {
		return ""
	}
	if _, skip := disabled[owner]; skip {
		return ""
	}
	return owner
}

// fallbackEligibleOwner walks pm.ActivePlugins() the legacy way — used only
// when OwnerForComponent has no entry for the required components (e.g. an
// embedded plugin auto-activated via LoadEmbedded without ever going through
// Reconcile). Preserves backward compatibility for tests that insert active
// plugins directly via InsertTestPlugin.
func fallbackEligibleOwner(pm *plugin.PluginManager, disabled map[string]struct{}, requiredComponents []string) string {
	for _, mp := range pm.ActivePlugins() {
		if mp == nil || mp.Discovered.Manifest == nil {
			continue
		}
		name := mp.Discovered.Manifest.Name
		if _, skip := disabled[name]; skip {
			continue
		}
		matches := true
		for _, component := range requiredComponents {
			if !mp.ActiveComps[component] {
				matches = false
				break
			}
		}
		if matches {
			return name
		}
	}
	return ""
}
