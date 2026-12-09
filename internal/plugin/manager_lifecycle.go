package plugin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"wefthq.dev/weft/internal/config"
)

// Activate activates specified components for a plugin.
// If the plugin is already active, the new components are merged in and the
// call returns nil without re-handshaking. This is critical: re-handshaking
// an already-running stdio plugin races with its read loop on the same
// scanner and will timeout, causing token pushes to be skipped.
func (pm *PluginManager) Activate(pluginName string, components []string) error {
	return pm.activate(context.Background(), pluginName, components)
}

func (pm *PluginManager) activate(ctx context.Context, pluginName string, components []string) error {
	pm.mu.Lock()
	if err := ctx.Err(); err != nil {
		pm.mu.Unlock()
		return err
	}

	mp, ok := pm.plugins[pluginName]
	if !ok {
		pm.mu.Unlock()
		return fmt.Errorf("plugin %q not loaded", pluginName)
	}
	if mp.State == StateFailed {
		pm.mu.Unlock()
		return fmt.Errorf("plugin %q is in failed state: %v", pluginName, mp.Error)
	}

	// If the stdio transport's read loop is already running, skip
	// handshake — re-handshaking races with the read loop on the same
	// scanner and will timeout. This covers both StateActive (normal
	// re-activation) and StateLoaded (after DeactivateComponents removed
	// all components but left the process running).
	alreadyRunning := false
	switch st := mp.Transport.(type) {
	case *StdioTransport:
		st.mu.Lock()
		alreadyRunning = st.readLoopStarted
		st.mu.Unlock()
	case *RecoverableTransport:
		if cur := st.CurrentTransport(); cur != nil {
			cur.mu.Lock()
			alreadyRunning = cur.readLoopStarted
			cur.mu.Unlock()
		}
	}
	if alreadyRunning {
		hadStorage := pm.hasStorageProvider()
		for _, comp := range components {
			if !mp.ActiveComps[comp] {
				pm.runtimeContext = nil
			}
			mp.ActiveComps[comp] = true
		}
		mp.State = StateActive
		hasStorage := pm.hasStorageProvider()
		pm.mu.Unlock()
		if !hadStorage && hasStorage {
			pm.notifyStorageListeners(true)
		}
		slog.Debug("plugin transport already running, merged components",
			"plugin", pluginName, "components", components)
		return nil
	}

	pm.runtimeContext = nil
	hadStorage := pm.hasStorageProvider()
	for _, comp := range components {
		mp.ActiveComps[comp] = true
	}
	transport := mp.Transport
	pm.mu.Unlock()

	// Start the transport if it supports it (e.g., stdio plugins need the
	// process running before they can handle requests).
	if rt, ok := transport.(*RecoverableTransport); ok {
		if err := rt.StartForHandshake(); err != nil {
			pm.mu.Lock()
			mp.State = StateFailed
			mp.Error = fmt.Errorf("transport start failed: %w", err)
			mp.ActiveComps = make(map[string]bool)
			pm.mu.Unlock()
			return fmt.Errorf("starting plugin %q transport: %w", pluginName, err)
		}
	} else if starter, ok := transport.(interface{ Start() error }); ok {
		if err := starter.Start(); err != nil {
			pm.mu.Lock()
			mp.State = StateFailed
			mp.Error = fmt.Errorf("transport start failed: %w", err)
			mp.ActiveComps = make(map[string]bool)
			pm.mu.Unlock()
			return fmt.Errorf("starting plugin %q transport: %w", pluginName, err)
		}
	}

	// For stdio transports, perform the init handshake to verify the plugin
	// is alive and speaking the correct protocol before marking it active.
	// Then start the read loop for ongoing request/response dispatch.
	var stdio *StdioTransport
	switch t := transport.(type) {
	case *StdioTransport:
		stdio = t
	case *RecoverableTransport:
		stdio = t.CurrentTransport()
	}
	if stdio != nil {
		resp, err := exchangeHandshakeContext(ctx, stdio, slog.Default(), handshakeTimeout)
		if err != nil {
			// Capture stderr from the child process for diagnostics. Stderr()
			// is already redacted by the transport; the extra pass keeps this
			// log site safe if another capture path is introduced later.
			stderr := stdio.redactDiagnosticString(string(stdio.Stderr()))
			pm.mu.Lock()
			mp.State = StateFailed
			mp.Error = fmt.Errorf("handshake failed: %w", err)
			mp.ActiveComps = make(map[string]bool)
			pm.mu.Unlock()
			if stderr != "" {
				slog.Error("plugin handshake failed",
					"plugin", pluginName, "error", err, "stderr", stderr)
			} else {
				slog.Error("plugin handshake failed",
					"plugin", pluginName, "error", err)
			}
			if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrHandshakeTimeout)) {
				stdio.abortStdio("plugin startup interrupted")
			}
			_ = transport.Close()
			return fmt.Errorf("plugin %q handshake failed: %w", pluginName, err)
		}
		slog.Info("plugin handshake succeeded",
			"plugin", pluginName,
			"version", resp.Version,
			"components", resp.Components,
		)
		// Start the background read loop now that handshake is done.
		stdio.StartReadLoop()
	}

	// Mark active only after transport start + handshake succeed.
	pm.mu.Lock()
	mp.State = StateActive
	hasStorage := pm.hasStorageProvider()
	pm.mu.Unlock()

	// Fire storage notification outside the lock to avoid deadlock.
	if !hadStorage && hasStorage {
		pm.notifyStorageListeners(true)
	}
	return nil
}

// ActivateFromConfig activates plugins based on config.PluginConfig settings.
// Activation errors are logged rather than propagated so that one failing
// plugin does not prevent other plugins from activating.
func (pm *PluginManager) ActivateFromConfig(plugins map[string]config.PluginConfig) {
	for name, pc := range plugins {
		mp, ok := pm.GetPlugin(name)
		if !ok || mp.Discovered.Manifest == nil {
			continue
		}

		supported := make(map[string]struct{})
		for _, component := range mp.Discovered.Manifest.EnabledComponents() {
			supported[component] = struct{}{}
		}

		var comps []string
		for _, component := range requestedComponents(pc) {
			if _, ok := supported[component]; !ok {
				continue
			}
			// Ownership guard: never (re)activate a component that Reconcile has
			// already assigned to a DIFFERENT plugin. ActivateFromConfig runs
			// after ownership resolution at both call sites (app boot:
			// bootStdioPlugins' Reconcile in initPlugins; workspace CLI:
			// resolveWorkspacePlugins). A stale config entry naming a SUPERSEDED
			// provider (e.g. bundled weft-local when a higher-precedence cloud
			// plugin owns "storage") would otherwise spawn the loser and open its
			// backing store, defeating the "never spawn a superseded provider"
			// boot guarantee. When the component is unowned (workspace's first
			// pass runs ActivateFromConfig BEFORE its Reconcile, so ownership is
			// still empty) or owned by THIS plugin, activation proceeds unchanged.
			if owner, owned := pm.OwnerForComponent(component); owned && owner != name {
				slog.Debug("skipping config activation of component owned by another plugin",
					"plugin", name,
					"component", component,
					"owner", owner,
				)
				continue
			}
			comps = append(comps, component)
		}
		if len(comps) > 0 {
			if err := pm.Activate(name, comps); err != nil {
				slog.Error("failed to activate plugin",
					"plugin", name,
					"components", comps,
					"error", err,
				)
			}
		}
	}
}

func requestedComponents(pc config.PluginConfig) []string {
	return pc.EnabledComponents()
}

// Deactivate deactivates a plugin and closes its transport.
func (pm *PluginManager) Deactivate(pluginName string) error {
	pm.mu.Lock()

	mp, ok := pm.plugins[pluginName]
	if !ok {
		pm.mu.Unlock()
		return fmt.Errorf("plugin %q not loaded", pluginName)
	}

	pm.runtimeContext = nil
	hadStorage := pm.hasStorageProvider()

	if mp.Transport != nil {
		if err := mp.Transport.Close(); err != nil {
			pm.mu.Unlock()
			return fmt.Errorf("closing transport for %q: %w", pluginName, err)
		}
	}

	mp.State = StateInactive
	mp.ActiveComps = make(map[string]bool)
	hasStorage := pm.hasStorageProvider()
	pm.mu.Unlock()

	// Fire storage notification outside the lock.
	if hadStorage && !hasStorage {
		pm.notifyStorageListeners(false)
	}
	return nil
}

// Close shuts down all active plugins.
func (pm *PluginManager) Close() error {
	pm.closeDaemonRouting()
	pm.mu.Lock()
	defer pm.mu.Unlock()

	pm.runtimeContext = nil
	var firstErr error
	for name, mp := range pm.plugins {
		if mp.State == StateActive && mp.Transport != nil {
			if err := mp.Transport.Close(); err != nil && firstErr == nil {
				firstErr = fmt.Errorf("closing plugin %q: %w", name, err)
			}
			mp.State = StateInactive
		}
	}
	return firstErr
}

// DeactivateComponents deactivates specific components for a plugin without
// closing the transport. The plugin remains loaded but with fewer active
// components. If no components remain active, the plugin state is set to
// StateLoaded (not StateInactive, which implies transport closure).
func (pm *PluginManager) DeactivateComponents(pluginName string, components []string) error {
	pm.mu.Lock()

	mp, ok := pm.plugins[pluginName]
	if !ok {
		pm.mu.Unlock()
		return fmt.Errorf("plugin %q not loaded", pluginName)
	}

	pm.runtimeContext = nil
	hadStorage := pm.hasStorageProvider()
	for _, comp := range components {
		delete(mp.ActiveComps, comp)
	}

	// If no components remain active, revert to loaded state.
	if len(mp.ActiveComps) == 0 {
		mp.State = StateLoaded
	}
	hasStorage := pm.hasStorageProvider()
	pm.mu.Unlock()

	// Fire storage notification outside the lock.
	if hadStorage && !hasStorage {
		pm.notifyStorageListeners(false)
	}
	return nil
}
