package authconfig

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

// BuildPluginConfigSnapshot builds the plugin ConfigSnapshot used by both the
// app's plugin initialization and the auth runtime config resolver. The
// snapshot merges plugin manifest defaults, user config, project config, and
// environment overrides (and optionally an explicit apiURL / per-project
// config).
//
// Deployment mode (basic/local/cloud) was retired: the snapshot no longer
// carries a "mode" key. Component ownership and bundle-tool selection are
// resolved purely by plugin source precedence.
func BuildPluginConfigSnapshot(projectRoot, apiURL string, cfg *config.Config, discovered []plugin.DiscoveredPlugin) coreplugin.ConfigSnapshot {
	userValues := readPluginConfigStringValues(userConfigPath())
	projectValues := readPluginConfigStringValues(projectConfigPath(projectRoot))
	manifestDefaults := pluginConfigDefaults(discovered)

	strings := make(map[string]string)
	slices := make(map[string][]string)

	if apiURL != "" {
		manifestDefaults["auth.api_url"] = apiURL
	}
	setResolvedString(strings, "auth.api_url", "WEFT_API_URL", manifestDefaults["auth.api_url"], userValues, projectValues)
	setResolvedString(strings, "auth.web_app_url", "WEB_APP_URL", manifestDefaults["auth.web_app_url"], userValues, projectValues)
	setResolvedString(strings, "auth.token_path", "WEFT_AUTH_TOKEN_PATH", manifestDefaults["auth.token_path"], userValues, projectValues)
	setResolvedString(strings, "auth.worker_api_url", "WEFT_WORKER_API_URL", manifestDefaults["auth.worker_api_url"], userValues, projectValues)

	if cfg != nil {
		if cfg.Process != "" {
			strings["process"] = cfg.Process
		}
		if len(cfg.ReviewRoots) > 0 {
			slices["review_roots"] = cfg.ReviewRoots
		}
		if len(cfg.PluginsDisabled) > 0 {
			slices["plugins_disabled"] = cfg.PluginsDisabled
		}
		// v10 P3: export.enabled must be forwarded to stdio plugin subprocesses
		// so they can open the SQLite store with the correct exportEnabled flag.
		// The flag controls whether JSON sidecar files are written on mutations.
		if cfg.ExportEnabled {
			strings["export.enabled"] = "true"
		} else {
			strings["export.enabled"] = "false"
		}
	}

	forwardPluginConfigKeys(strings, slices, projectRoot, plugin.ConfigKeySpecs(discovered))

	return coreplugin.NewConfigSnapshot(strings, slices)
}

// forwardPluginConfigKeys resolves each plugin-contributed config key (declared
// by an active plugin) through the same per-key tier merge host keys use and
// writes its value into the snapshot: a bool/string into strings, a string list
// into slices. CRITICAL: a key is forwarded ONLY when an operator set it in some
// tier (it appears in ResolvedConfig.PluginValues). An unset key is OMITTED so
// snapshot.Has(key) is false and the plugin applies its own default. The host
// never fabricates a value for an unset key — a fabricated default is a "config
// that lies", so the plugin, not the host, owns the default.
func forwardPluginConfigKeys(dst map[string]string, dstSlices map[string][]string, projectRoot string, specs []config.PluginKeySpec) {
	if len(specs) == 0 {
		return
	}
	resolved, err := config.ResolveWithKeys(projectRoot, config.NewKeySet(specs))
	if err != nil || resolved == nil {
		return
	}
	byName := make(map[string]config.PluginKeySpec, len(specs))
	for _, s := range specs {
		byName[s.Name] = s
	}
	for name, raw := range resolved.PluginValues {
		spec, ok := byName[name]
		if !ok {
			continue
		}
		switch spec.Type {
		case config.PluginKeyBool:
			var b bool
			if err := json.Unmarshal(raw, &b); err == nil {
				dst[name] = strconv.FormatBool(b)
			}
		case config.PluginKeyString:
			var s string
			if err := json.Unmarshal(raw, &s); err == nil {
				dst[name] = s
			}
		case config.PluginKeyStringList:
			var list []string
			if err := json.Unmarshal(raw, &list); err == nil {
				dstSlices[name] = list
			}
		}
	}
}

func pluginConfigDefaults(discovered []plugin.DiscoveredPlugin) map[string]string {
	defaults := make(map[string]string)
	for _, dp := range prioritizedPlugins(discovered) {
		manifest := dp.Manifest
		if manifest == nil {
			continue
		}
		if defaults["auth.api_url"] == "" {
			if apiURL := pluginAPIURL(manifest); apiURL != "" {
				defaults["auth.api_url"] = apiURL
			}
		}
		for _, key := range []string{"auth.web_app_url", "auth.worker_api_url", "auth.token_path"} {
			if defaults[key] != "" {
				continue
			}
			if value := pluginAuthConfigString(manifest, key); value != "" {
				defaults[key] = value
			}
		}
	}
	return defaults
}

func prioritizedPlugins(discovered []plugin.DiscoveredPlugin) []plugin.DiscoveredPlugin {
	prioritized := make([]plugin.DiscoveredPlugin, 0, len(discovered))
	// SourceBundled is last (lowest precedence) so a bundled plugin's manifest
	// defaults are honored when no higher-precedence source supplies them. This
	// matches the source order in internal/plugin.ConfigKeySpecs; omitting
	// bundled here silently dropped bundled-plugin manifest defaults.
	for _, source := range []string{plugin.SourceProject, plugin.SourceUser, plugin.SourceInstalled, plugin.SourceEmbedded, plugin.SourceBundled} {
		for _, dp := range discovered {
			if dp.Source == source {
				prioritized = append(prioritized, dp)
			}
		}
	}
	return prioritized
}

func pluginAPIURL(manifest *plugin.Manifest) string {
	if manifest == nil {
		return ""
	}
	if value := pluginAuthConfigString(manifest, "auth.api_url"); value != "" {
		return value
	}
	if manifest.Transport != "http" || manifest.Endpoint == "" {
		return ""
	}
	parsed, err := url.Parse(manifest.Endpoint)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return manifest.Endpoint
}

func pluginAuthConfigString(manifest *plugin.Manifest, key string) string {
	if manifest == nil {
		return ""
	}
	authComponent := manifest.Components.Get("auth")
	if authComponent == nil || authComponent.Config == nil {
		return ""
	}
	configKey := key
	if prefix := "auth."; len(key) > len(prefix) && key[:len(prefix)] == prefix {
		configKey = key[len(prefix):]
	}
	if value, ok := authComponent.Config[configKey].(string); ok {
		return value
	}
	return ""
}

func setResolvedString(dst map[string]string, key, envKey, fallback string, userValues, projectValues map[string]string) {
	value := fallback
	present := fallback != ""
	if v, ok := userValues[key]; ok {
		value = v
		present = true
	}
	if v, ok := projectValues[key]; ok {
		value = v
		present = true
	}
	if v, ok := os.LookupEnv(envKey); ok {
		value = v
		present = true
	}
	if present {
		dst[key] = value
	}
}

func readPluginConfigStringValues(path string) map[string]string {
	values := make(map[string]string)
	if path == "" {
		return values
	}
	data, err := readAuthFile(path)
	if err != nil {
		return values
	}
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return values
	}
	for _, key := range []string{"auth.api_url", "auth.web_app_url", "auth.worker_api_url", "auth.token_path"} {
		if value, ok := raw[key].(string); ok {
			values[key] = value
		}
	}
	return values
}

func userConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".weft", "config.json")
}

func projectConfigPath(projectRoot string) string {
	if projectRoot == "" {
		return ""
	}
	return filepath.Join(projectRoot, ".weft", "config.json")
}
