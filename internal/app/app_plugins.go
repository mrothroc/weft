package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sort"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

// initPlugins discovers plugins from the manifest registry, loads them, and
// activates the components requested in config for the installed set.
func initPlugins(ctx context.Context, dbPath, projectRoot string, cfg *config.Config, apiURL string, capReg *capability.Registry, policy *canonicalStorePolicy, static ...[]plugin.DiscoveredPlugin) pluginResult {
	pluginMgr := plugin.NewPluginManager()
	toolsHandler := plugin.NewToolsHandler()

	var discovered []plugin.DiscoveredPlugin
	var discoverErr error
	if len(static) == 0 {
		discovered, discoverErr = plugin.DiscoverEnabled(projectRoot, cfg)
	} else {
		disabled := plugin.DisabledSetFromConfig(cfg.PluginsDisabled)
		for _, dp := range static[0] {
			_, off := disabled[dp.Manifest.Name]
			if !off && !dp.Manifest.ConsumesLocalStore {
				discovered = append(discovered, dp)
			}
		}
	}
	configSnapshot := authconfig.BuildPluginConfigSnapshot(projectRoot, apiURL, cfg, discovered)
	if discoverErr != nil {
		slog.Warn("plugin discovery failed", "error", discoverErr)
		return pluginResult{
			pluginMgr:      pluginMgr,
			toolsHandler:   toolsHandler,
			configSnapshot: configSnapshot,
			bootErr:        discoverErr,
		}
	}

	discovered, envErr := plugin.AttachPluginEnvironment(discovered, dbPath, projectRoot, configSnapshot)
	if envErr != nil {
		return pluginResult{pluginMgr: pluginMgr, toolsHandler: toolsHandler, configSnapshot: configSnapshot, bootErr: envErr}
	}

	disabledSet := plugin.DisabledSetFromConfig(cfg.PluginsDisabled)
	allPlugins := discovered

	if len(allPlugins) > 0 {
		if loadErr := pluginMgr.Load(allPlugins); loadErr != nil {
			slog.Warn("plugin loading failed", "error", loadErr)
		} else {
			slog.Info("plugins loaded", "count", len(allPlugins))
		}
	}

	// A foreground ad hoc workspace has its own Git common directory.
	// Bootstrap the selected gate verifier before any plugin starts.
	if err := plugin.ApplyLeaseRootEnvironment(ctx, pluginMgr); err != nil {
		return pluginResult{pluginMgr: pluginMgr, toolsHandler: toolsHandler, configSnapshot: configSnapshot, bootErr: err}
	}

	if len(static) == 0 {
		bootstrapContext, bootstrapCancel := context.WithTimeout(context.Background(), 10*time.Second)
		bootstrapErr := plugin.ApplyAdhocReferenceEnvironment(bootstrapContext, pluginMgr, projectRoot)
		bootstrapCancel()
		if bootstrapErr != nil {
			return pluginResult{pluginMgr: pluginMgr, toolsHandler: toolsHandler, configSnapshot: configSnapshot, bootErr: bootstrapErr}
		}
	}

	canonicalAbsent, policyErr := prepareStoreReadPolicy(pluginMgr, dbPath, projectRoot, policy, os.Stat)
	if policyErr != nil {
		return pluginResult{pluginMgr: pluginMgr, toolsHandler: toolsHandler, configSnapshot: configSnapshot, bootErr: policyErr}
	}

	// Boot all successfully loaded stdio plugins so that transport failures
	// (missing binary, handshake timeout, crash) are detected at startup
	// rather than on first request. Returns the list of heartbeat dispatchers
	// started for active plugins; callers must call Stop on each before exit.
	//
	// The config snapshot drives ownership resolution: boot reconciles
	// component ownership FIRST and then spawns only the plugins that win at
	// least one component. A plugin superseded by a higher-precedence provider
	// (e.g. bundled weft-local when the cloud plugin is installed) owns zero
	// components and is skipped — it never spawns, so it never opens/migrates
	// a foreign local store at handshake.
	heartbeats, bootErr := bootStdioPlugins(pluginMgr, configSnapshot)
	if bootErr != nil {
		return pluginResult{pluginMgr: pluginMgr,
			toolsHandler: toolsHandler, configSnapshot: configSnapshot,
			heartbeats: heartbeats, bootErr: bootErr}
	}

	// Filter cfg.Plugins so disabled plugins are not activated even if a stale
	// config entry mentions them.
	enabledPlugins := cfg.Plugins
	if len(disabledSet) > 0 && len(cfg.Plugins) > 0 {
		enabledPlugins = make(map[string]config.PluginConfig, len(cfg.Plugins))
		for name, pc := range cfg.Plugins {
			if _, skip := disabledSet[name]; skip {
				continue
			}
			enabledPlugins[name] = pc
		}
	}
	// Activation ordering:
	// ActivateFromConfig runs AFTER bootStdioPlugins' Reconcile, so ownership is
	// already resolved here. This is safe on two counts: (1) ActivateFromConfig
	// carries an ownership guard that skips any component owned by a different
	// plugin, so a stale config entry naming a superseded provider cannot
	// resurrect it; and (2) activateByManifest (app.go, right after initPlugins)
	// runs a second Reconcile that converges ActiveComps to the ownership map as
	// a backstop. Both properties are covered by TestActivateFromConfig_
	// SkipsSupersededOwner and TestReconcile_ConvergesSupersededActiveComp.
	pluginMgr.ActivateFromConfig(enabledPlugins)

	return pluginResult{
		canonicalAbsent: canonicalAbsent,
		pluginMgr:       pluginMgr,
		toolsHandler:    toolsHandler,
		configSnapshot:  configSnapshot,
		heartbeats:      heartbeats,
	}
}

// bootStdioPlugins resolves component ownership by source precedence and then
// starts only the stdio plugins that win at least one component. Plugins that
// fail to start or handshake are marked StateFailed in the plugin manager; the
// error is logged but does not abort boot. An empty selected review vocabulary
// returns a hard boot error. This is called once per initPlugins
// invocation so that transport failures are detected eagerly at startup rather
// than on first request.
//
// The skip predicate is ZERO components owned AFTER Reconcile, not zero
// DECLARED. A plugin retains (declared - components won by higher-precedence
// declarers) and boots iff that retained set is non-empty.
//
// Ownership is computed via PluginManager.Reconcile against the supplied config
// snapshot. Reconcile is the single authoritative ownership resolver and is
// idempotent — the later activateByManifest pass re-runs it harmlessly.
// A provider can retain protocol-only ownership after its other components
// are superseded. For example, weft-local can still serve the Git protocol
// after a higher-precedence plugin takes storage, daemon, patterns and gates.
// Bundle-tool admission checks tool-bearing ownership separately.
//
// weft-platform and weft-sdlc are the asset-only skip examples: they declare
// zero runtime components, stay loaded so their assets remain discoverable,
// and spawn no runtime process. The retained set is a property of what the
// active higher-precedence plugin declares, not a fixed fact about weft-local;
// see TestBootStdioPlugins_RetainedComponentSet in
// plugin_supersession_test.go. Skipping a truly empty retained set prevents a
// superseded plugin from opening or migrating a foreign local store during
// handshake (the plugin_eof / "no such table" crash class).
//
// Returns the HeartbeatDispatchers started for successfully activated plugins.
// Callers must call Stop on each dispatcher before process exit.
func bootStdioPlugins(pm *plugin.PluginManager, snapshot coreplugin.ConfigSnapshot) (map[string]*plugin.HeartbeatDispatcher, error) {
	if pm == nil {
		return nil, nil
	}

	// Resolve ownership first. Reconcile activates winners (spawning their
	// transports) and converges ActiveComps with the ownership map, so the
	// loop below only needs to attach heartbeats and cover any winner that
	// Reconcile did not already activate.
	if _, err := pm.Reconcile(snapshot); err != nil {
		var diagnostic *plugin.ReviewOwnerDeclaresNoGateTypesError
		if errors.As(err, &diagnostic) || errors.Is(err, plugin.ErrCapabilityConflict) {
			return nil, err
		}
		// A reconcile error means at least one winner failed to activate; the
		// already-activated winners remain usable. Log and continue so the
		// remaining boot work (heartbeats) still runs.
		slog.Error("plugin ownership reconcile failed at boot", "error", err)
	}
	ownership := pm.OwnershipSnapshot()

	heartbeats := make(map[string]*plugin.HeartbeatDispatcher)
	for _, mp := range pm.AllPlugins() {
		if mp == nil || mp.Discovered.Manifest == nil {
			continue
		}
		if mp.Discovered.Manifest.Transport != "stdio" {
			continue
		}
		if mp.State == plugin.StateFailed {
			// Already failed during Load (e.g. missing binary) or during the
			// reconcile activation above; skip.
			continue
		}
		name := mp.Discovered.Manifest.Name

		// Only boot plugins that own at least one component after Reconcile.
		// A plugin owning zero components is either superseded by a
		// higher-precedence provider or asset-only — in both cases spawning it
		// is wrong (the superseded provider must not touch its backing store).
		ownedComps := componentsOwnedBy(name, ownership)
		if len(ownedComps) == 0 {
			slog.Debug("skipping stdio plugin at boot, owns zero components after reconcile",
				"plugin", name,
			)
			continue
		}

		// Reconcile already activates winners; Activate is an idempotent merge
		// for an already-running transport, so this both covers any winner not
		// yet spawned and is a no-op for those already up.
		if err := pm.Activate(name, ownedComps); err != nil {
			slog.Error("stdio plugin failed to start at boot",
				"plugin", name,
				"error", err,
			)
			continue
		}
		slog.Info("stdio plugin booted successfully", "plugin", name, "components", ownedComps)

		// Wire a HeartbeatDispatcher for the activated plugin so that
		// unresponsive plugins are detected and restarted automatically.
		// The dispatcher is started immediately and callers must call Stop()
		// before process exit.
		if hb := startPluginHeartbeat(pm, name); hb != nil {
			heartbeats[name] = hb
		}
	}
	return heartbeats, nil
}

// componentsOwnedBy returns the sorted set of components the named plugin owns
// in the given ownership map. Returns an empty slice when the plugin owns
// nothing.
func componentsOwnedBy(name string, ownership map[string]string) []string {
	var owned []string
	for comp, owner := range ownership {
		if owner == name {
			owned = append(owned, comp)
		}
	}
	sort.Strings(owned)
	return owned
}

// startPluginHeartbeat starts a HeartbeatDispatcher for an activated stdio
// plugin and returns it, or nil if the plugin is absent or not backed by a
// RecoverableTransport (e.g. HTTP transports manage their own health checks).
// Shared by boot and ReloadPlugin so a reloaded plugin's fresh transport gets
// a fresh dispatcher.
func startPluginHeartbeat(pm *plugin.PluginManager, name string) *plugin.HeartbeatDispatcher {
	mp, ok := pm.GetPlugin(name)
	if !ok {
		return nil
	}
	rt, ok := mp.Transport.(*plugin.RecoverableTransport)
	if !ok {
		return nil
	}
	policy := plugin.NewIdleRestartPolicy(rt, name, slog.Default())
	hb := plugin.NewHeartbeatDispatcher(rt, name, policy, plugin.DefaultHeartbeatConfig())
	hb.Start()
	return hb
}

func extractActiveMetaWorkflows(pluginMgr *plugin.PluginManager, projectRoot string) {
	for _, mp := range pluginMgr.ActivePlugins() {
		if mp.ActiveComps["meta"] && mp.Transport != nil {
			plugin.ExtractMetaWorkflow(
				context.Background(),
				mp.Transport,
				mp.Discovered.Manifest.Name,
				projectRoot,
			)
		}
	}
}
