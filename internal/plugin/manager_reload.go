package plugin

import (
	"fmt"
	"log/slog"
	"os"
	"slices"
)

// ReloadResult describes the outcome of a per-plugin reload. ReactivatedComps
// is the set of components that the previous instance had active and that the
// new instance has re-activated. Anything in PreviouslyActiveComps that is NOT
// in ReactivatedComps was active before but failed to re-activate after the
// reload (typically because the new binary failed handshake).
type ReloadResult struct {
	Plugin                string
	PreviouslyActiveComps []string
	ReactivatedComps      []string
	NewVersion            string
}

// ReloadPlugin tears down the in-memory state for the named plugin, re-reads
// its manifest from disk, and re-activates the components that were active
// before the reload. This is the host-side primitive behind `weft plugin
// reload` and the equivalent MCP control-plane action: it lets plugin
// developers iterate on the binary + manifest without restarting the entire
// MCP server (and therefore the entire Claude Code session).
//
// Reload is only valid for disk-discovered plugins. Embedded plugins (Source
// == SourceEmbedded) have no on-disk manifest to re-read and their code is
// compiled into the host binary; ReloadPlugin returns an error in that case.
//
// Reload preserves:
//   - the previous Source (project/user/installed)
//   - Env / BlockedEnv except host-managed login names, resolved anew on Load
//   - the set of components that were active prior to reload
//
// Reload does NOT re-run cross-plugin dependency validation. The plugin was
// already accepted into the manager once; reload is intended for live code
// iteration, not for installing a different plugin under the same name.
//
// Callers that want notifications/tools/list_changed to flow to MCP clients
// should call PluginManager.Reconcile (or its host wrapper) after a successful
// reload. ReloadPlugin itself stays narrow: it owns just the per-plugin
// teardown + respawn so the ownership/notification machinery can stay a single
// authoritative source.
func (pm *PluginManager) ReloadPlugin(name string) (*ReloadResult, error) {
	pm.mu.Lock()
	mp, ok := pm.plugins[name]
	if !ok {
		pm.mu.Unlock()
		return nil, fmt.Errorf("plugin %q is not loaded", name)
	}
	if mp.Discovered.Source == SourceEmbedded || mp.Discovered.Dir == "" {
		pm.mu.Unlock()
		return nil, fmt.Errorf("plugin %q is embedded; reload is only supported for disk-installed plugins", name)
	}

	// Invalidate pinned admissions before teardown, including failed reloads.
	mp.bindingRevision++
	pm.runtimeContext = nil

	// Snapshot what we need to recreate the plugin AFTER the teardown.
	previousDir := mp.Discovered.Dir
	previousSource := mp.Discovered.Source
	previousEnv := copyEnvMap(mp.Discovered.Env)
	previousBlockedEnv := append([]string(nil), mp.Discovered.BlockedEnv...)
	// Discard only policy-managed login settings. Undeclared observe-mode
	// plugins retain their ordinary caller overlays across reload.
	if rt, ok := mp.Transport.(*RecoverableTransport); ok && (rt.envMode == EnvModeEnforce || mp.Discovered.Manifest.ConsumesLoginName) {
		for key := range previousEnv {
			if isLoginNameKey(key) {
				delete(previousEnv, key)
			}
		}
		previousBlockedEnv = slices.DeleteFunc(previousBlockedEnv, isLoginNameKey)
	}
	prevComps := make([]string, 0, len(mp.ActiveComps))
	for c, active := range mp.ActiveComps {
		if active {
			prevComps = append(prevComps, c)
		}
	}
	pm.mu.Unlock()

	// Tear down current transport. Deactivate also fires storage listeners
	// (transitioning hadStorage -> !hasStorage) so consumers see the plugin
	// drop out before we bring it back up. The re-activate below will fire
	// the inverse transition.
	if err := pm.Deactivate(name); err != nil {
		return nil, fmt.Errorf("deactivating %q for reload: %w", name, err)
	}

	// Remove the old ManagedPlugin entry entirely so Load can re-insert
	// with a fresh transport. Without this, Load would early-return because
	// of name collision (it builds an internal `names` map for dep checks
	// but inserts into pm.plugins unconditionally — re-inserting silently
	// would leak the old failed/inactive entry's listeners and stderr buf).
	pm.mu.Lock()
	delete(pm.plugins, name)
	pm.mu.Unlock()

	// Re-discover from disk so any manifest edits (new components, new env
	// declarations, new binary path) take effect on reload, not just on
	// next host restart.
	dp, err := rediscoverFromDir(previousDir, previousSource)
	if err != nil {
		return nil, fmt.Errorf("re-discovering %q from %s: %w", name, previousDir, err)
	}
	if dp.Manifest.Name != name {
		return nil, fmt.Errorf("manifest at %s declares plugin name %q, expected %q (rename detected, refusing to reload)", previousDir, dp.Manifest.Name, name)
	}
	dp.Env = previousEnv
	dp.BlockedEnv = previousBlockedEnv

	// Reuse the standard Load pipeline so transport construction +
	// validation paths stay single-sourced. Load handles either stdio or
	// http transport setup. Dependency validation runs against the single
	// plugin we pass in; deps from the rest of pm.plugins are not visible
	// to that pass — but reload is a developer-loop primitive and the
	// developer just demonstrated that deps were satisfied at first load.
	if err := pm.Load([]DiscoveredPlugin{*dp}); err != nil {
		return nil, fmt.Errorf("re-loading %q: %w", name, err)
	}

	// Re-activate the components that were active before reload. Any
	// component that fails to re-activate is dropped from the result so
	// callers can surface a partial-success message.
	var reactivated []string
	if len(prevComps) > 0 {
		if err := pm.Activate(name, prevComps); err != nil {
			slog.Warn("plugin reload activation failed",
				"plugin", name,
				"components", prevComps,
				"error", err,
			)
		} else {
			reactivated = append(reactivated, prevComps...)
		}
	}

	return &ReloadResult{
		Plugin:                name,
		PreviouslyActiveComps: prevComps,
		ReactivatedComps:      reactivated,
		NewVersion:            dp.Manifest.Version,
	}, nil
}

// rediscoverFromDir loads a DiscoveredPlugin from the given absolute plugin
// directory. It mirrors the per-plugin half of plugin.Discover but operates on
// a single directory so callers don't have to scan ~/.weft/plugins and then
// pick out the one they want.
//
// Used by ReloadPlugin so the reload picks up manifest edits, not just binary
// changes.
func rediscoverFromDir(dir, source string) (*DiscoveredPlugin, error) {
	if dir == "" {
		return nil, fmt.Errorf("plugin directory is empty")
	}
	if info, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("plugin directory %s: %w", dir, err)
	} else if !info.IsDir() {
		return nil, fmt.Errorf("plugin directory %s is not a directory", dir)
	}

	// Prefer plugin.json (matches the precedence in plugin.scanPluginDir).
	if dp, err := tryPluginJSON(dir, source, true); err != nil {
		return nil, err
	} else if dp != nil {
		return dp, nil
	}
	if dp, err := tryPluginYAML(dir, source, true); err != nil {
		return nil, err
	} else if dp != nil {
		return dp, nil
	}
	return nil, fmt.Errorf("no plugin.json or plugin.yaml found in %s", dir)
}

func copyEnvMap(src map[string]string) map[string]string {
	if src == nil {
		return nil
	}
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}
