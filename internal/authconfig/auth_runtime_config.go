// Package authconfig resolves auth-related runtime configuration (API URL,
// worker API URL, web app URL, token path) from project config, user config,
// plugin manifests, and environment overrides.
//
// This package was extracted from internal/app so that the daemon worker
// (and other callers that need the resolved worker API base URL) do not have
// to import the full app construction surface just to read a config-derived URL.
package authconfig

import (
	"sort"
	"wefthq.dev/weft/internal/plugin"
)

// RuntimeConfig holds the resolved auth-related runtime configuration values.
type RuntimeConfig struct {
	APIURL       string
	WebAppURL    string
	TokenPath    string
	WorkerAPIURL string
}

// Load resolves the auth runtime configuration for the given project root.
// It merges plugin manifest defaults, user config, project config, and
// environment overrides.
func Load(projectRoot string) RuntimeConfig {
	discovered, err := plugin.DiscoverEnabled(projectRoot, nil)
	if err != nil {
		discovered = nil
	}

	snapshot := BuildPluginConfigSnapshot(projectRoot, "", nil, discovered)
	apiURL := snapshot.String("auth.api_url")
	workerURL := snapshot.String("auth.worker_api_url")
	if workerURL == "" {
		workerURL = apiURL
	}

	return RuntimeConfig{
		APIURL:       apiURL,
		WebAppURL:    snapshot.String("auth.web_app_url"),
		TokenPath:    snapshot.String("auth.token_path"),
		WorkerAPIURL: workerURL,
	}
}

// AuthAPIURL returns the resolved auth API URL for the given project.
func AuthAPIURL(projectRoot string) string {
	return Load(projectRoot).APIURL
}

// AuthWorkerAPIBaseURL returns the resolved worker API base URL for the given
// project. Falls back to the auth API URL when no explicit worker API URL is
// configured.
func AuthWorkerAPIBaseURL(projectRoot string) string {
	return Load(projectRoot).WorkerAPIURL
}

// DisabledAuthURLProviders is diagnostic inventory only. Disabled defaults are
// never used as runtime configuration or to start a provider.
func DisabledAuthURLProviders(projectRoot string) []string {
	disabled, err := plugin.ResolveDisabledSet(projectRoot, nil)
	if err != nil {
		return nil
	}
	discovered, err := plugin.DiscoverAllIncludingDisabled(projectRoot)
	if err != nil {
		return nil
	}
	var names []string
	for _, p := range discovered {
		if p.Manifest == nil {
			continue
		}
		if _, ok := disabled[p.Manifest.Name]; ok && pluginAPIURL(p.Manifest) != "" {
			names = append(names, p.Manifest.Name)
		}
	}
	sort.Strings(names)
	return names
}
