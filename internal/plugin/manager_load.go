package plugin

import (
	"fmt"
	"log/slog"
	"os"
	"reflect"

	"wefthq.dev/weft/internal/config"
)

// Load creates transports for each discovered plugin and marks them as loaded.
// Dependencies are checked against the set of loaded plugins.
func (pm *PluginManager) Load(discovered []DiscoveredPlugin) error {
	return pm.LoadSubset(discovered, discovered)
}

// LoadSubset checks dependencies against inventory but constructs transports and
// checks credentials only for runnable. Inventory descriptors never become active.
func (pm *PluginManager) LoadSubset(runnable, inventory []DiscoveredPlugin) error {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	// First pass: register all plugin names for dependency checking.
	names := make(map[string]string) // name -> version
	for _, dp := range inventory {
		if dp.Manifest == nil {
			return fmt.Errorf("plugin inventory contains no manifest")
		}
		names[dp.Manifest.Name] = dp.Manifest.Version
	}

	// Second pass: validate dependencies, run full validation, and create transports.
	for _, dp := range runnable {
		matched := false
		for _, candidate := range inventory {
			if dp.Manifest != nil && candidate.Source == dp.Source && candidate.Dir == dp.Dir && reflect.DeepEqual(candidate.Manifest, dp.Manifest) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("runnable plugin does not match inventory")
		}
		if err := ValidateManifestFull(dp.Manifest); err != nil {
			return fmt.Errorf("plugin %q: %w", dp.Manifest.Name, err)
		}
		for _, dep := range dp.Manifest.Dependencies {
			if _, ok := names[dep.Name]; !ok {
				return fmt.Errorf("plugin %q requires dependency %q which is not installed", dp.Manifest.Name, dep.Name)
			}
		}
		pm.publicationOwnershipReady = false
		// Check credential availability.
		for _, cred := range dp.Manifest.Credentials {
			if os.Getenv(cred.EnvVar) == "" {
				if cred.Required {
					return fmt.Errorf("plugin %q requires credential %q (env: %s)", dp.Manifest.Name, cred.Name, cred.EnvVar)
				}
				slog.Warn("plugin credential not set", "plugin", dp.Manifest.Name, "credential", cred.Name, "env_var", cred.EnvVar)
			}
		}

		if dp.Manifest.Transport == "stdio" {
			normalizeLoginEnvironment(&dp)
		}
		mp := &ManagedPlugin{
			Discovered:  dp,
			State:       StateLoaded,
			ActiveComps: make(map[string]bool),
		}
		if dp.missingBundledRuntime != nil {
			mp.State = StateFailed
			mp.Error = fmt.Errorf("embedded metadata for plugin %q has no runtime transport", dp.Manifest.Name)
			pm.plugins[dp.Manifest.Name] = mp
			continue
		}

		switch dp.Manifest.Transport {
		case "stdio":
			binPath, err := ResolveBinary(dp.Manifest.Binary, dp.Dir)
			if err != nil {
				mp.State = StateFailed
				mp.Error = fmt.Errorf("resolving binary: %w", err)
				pm.plugins[dp.Manifest.Name] = mp
				continue
			}
			// The per-request backstop is derived from this plugin's declared
			// tool timeouts (RecoveryRequestTimeout); a shorter caller deadline
			// still wins inside Send.
			cfg := DefaultRecoveryConfig()
			cfg.RequestTimeout = RecoveryRequestTimeout(dp.Manifest)
			rt := NewRecoverableTransport(binPath, cfg)
			rt.requestAdmission = pm.protocolOnlyRequestAdmission(mp)
			// Propagate extra env vars before the process starts.
			for k, v := range dp.Env {
				rt.SetEnv(k, v)
			}
			// Block inherited env vars (e.g., operator credentials when the
			// plugin manifest does not declare consumes_credentials).
			for _, k := range dp.BlockedEnv {
				rt.UnsetEnv(k)
			}
			// Declaration gating is mandatory for every loader, including
			// observe mode and explicit caller overlays. Recovery replays it.
			// Worker admission credentials use a separate, later override.
			if !dp.Manifest.ConsumesCredentials {
				for _, key := range CredentialEnvKeys() {
					rt.UnsetEnv(key)
				}
			}
			mp.Transport = rt
		case "http":
			endpoint := dp.Manifest.Endpoint
			if endpoint != "" {
				resolved, err := SubstituteEnv(endpoint)
				if err != nil {
					mp.State = StateFailed
					mp.Error = fmt.Errorf("resolving endpoint: %w", err)
					pm.plugins[dp.Manifest.Name] = mp
					continue
				}
				endpoint = resolved
			}
			var transport *HTTPTransport
			if dp.Manifest.Auth != nil {
				var err error
				transport, err = NewHTTPTransportWithAuth(endpoint, dp.Manifest.Auth, dp.Manifest.ConsumesCredentials, WithHTTPRequestTimeout(RecoveryRequestTimeout(dp.Manifest)))
				if err != nil {
					mp.State = StateFailed
					mp.Error = fmt.Errorf("creating authenticated transport: %w", err)
					pm.plugins[dp.Manifest.Name] = mp
					continue
				}
			} else {
				transport = NewHTTPTransport(endpoint, WithHTTPRequestTimeout(RecoveryRequestTimeout(dp.Manifest)))
			}
			transport.requestAdmission = pm.protocolOnlyRequestAdmission(mp)
			mp.Transport = transport
		default:
			mp.State = StateFailed
			mp.Error = fmt.Errorf("unsupported transport: %s", dp.Manifest.Transport)
		}

		pm.plugins[dp.Manifest.Name] = mp
	}

	return nil
}

// LoadEmbedded registers an embedded plugin from a parsed manifest.
// Embedded plugins have no transport (their functionality is built into the
// binary) and are auto-activated with all enabled components. If a plugin
// with the same name is already loaded (e.g., from disk discovery), the
// existing one takes precedence and the embedded version is skipped.
func (pm *PluginManager) LoadEmbedded(m *Manifest) {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	// If a disk-discovered plugin with the same name is already loaded,
	// the user-installed version takes precedence over embedded.
	if _, exists := pm.plugins[m.Name]; exists {
		return
	}

	mp := &ManagedPlugin{
		Discovered: DiscoveredPlugin{
			Manifest: m,
			Dir:      "",
			Source:   SourceEmbedded,
		},
		State:       StateActive,
		ActiveComps: make(map[string]bool),
	}

	// Auto-activate all enabled components.
	for _, comp := range m.EnabledComponents() {
		mp.ActiveComps[comp] = true
	}

	pm.plugins[m.Name] = mp
	pm.publicationOwnershipReady = false
}

// LoadEmbeddedWithTransport registers an embedded plugin with an explicit transport.
// This is used when the embedded plugin needs to handle requests (e.g., pattern
// YAML serving) rather than relying on built-in code paths. If a plugin with
// the same name is already loaded, the existing one takes precedence.
func (pm *PluginManager) LoadEmbeddedWithTransport(m *Manifest, transport Transport) {
	pm.LoadDiscoveredWithTransport(DiscoveredPlugin{
		Manifest: m,
		Dir:      "",
		Source:   SourceEmbedded,
	}, transport)
}

// LoadDiscoveredWithTransport registers a discovered plugin with an explicit
// transport while preserving its discovery metadata.
func (pm *PluginManager) LoadDiscoveredWithTransport(dp DiscoveredPlugin, transport Transport) {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	if _, exists := pm.plugins[dp.Manifest.Name]; exists {
		return
	}

	mp := &ManagedPlugin{
		Discovered:  dp,
		Transport:   transport,
		State:       StateActive,
		ActiveComps: make(map[string]bool),
	}

	for _, comp := range dp.Manifest.EnabledComponents() {
		mp.ActiveComps[comp] = true
	}

	pm.plugins[dp.Manifest.Name] = mp
	pm.publicationOwnershipReady = false
}

// ValidatePluginConfigs checks that plugin names in the config map correspond
// to loaded plugins. It returns warnings for config entries that reference
// plugins not currently installed/loaded.
func (pm *PluginManager) ValidatePluginConfigs(plugins map[string]config.PluginConfig) []string {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	var warnings []string
	for name := range plugins {
		if _, ok := pm.plugins[name]; !ok {
			warnings = append(warnings, fmt.Sprintf("config references plugin %q which is not installed", name))
		}
	}
	return warnings
}
