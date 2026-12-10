package plugin

import (
	"fmt"
	"log/slog"

	"wefthq.dev/weft/internal/config"
)

// ResolveDisabledSet is the host's plugin enablement policy. A non-nil config
// is an already resolved app snapshot; otherwise resolve project and user tiers
// exactly as app boot does. Configuration errors refuse discovery.
func ResolveDisabledSet(projectRoot string, resolved *config.Config) (map[string]struct{}, error) {
	if resolved == nil {
		cfg, err := config.Resolve(projectRoot)
		if err != nil {
			return nil, fmt.Errorf("resolve plugin enablement for %q: %w", projectRoot, err)
		}
		resolved = cfg.Config
	}
	return DisabledSetFromConfig(resolved.PluginsDisabled), nil
}

// DiscoverEnabled discovers only plugins the operator permits to run. Filtering
// precedes environment attachment, loading, credentials, and activation.
func DiscoverEnabled(projectRoot string, resolved *config.Config, strict ...bool) ([]DiscoveredPlugin, error) {
	disabled, err := ResolveDisabledSet(projectRoot, resolved)
	if err != nil {
		return nil, err
	}
	discovered, err := DiscoverAllIncludingDisabled(projectRoot, strict...)
	if err != nil {
		return nil, err
	}
	return FilterEnabled(projectRoot, discovered, disabled), nil
}

// FilterEnabled applies a resolved disabled set to discovered plugins. It
// preserves discovery order and logs each skipped declaration with its source.
func FilterEnabled(projectRoot string, discovered []DiscoveredPlugin, disabled map[string]struct{}) []DiscoveredPlugin {
	enabled := make([]DiscoveredPlugin, 0, len(discovered))
	for _, dp := range discovered {
		if _, skip := disabled[dp.Manifest.Name]; skip {
			slog.Info("plugin disabled via plugins_disabled, skipping load", "plugin", dp.Manifest.Name, "source", dp.Source, "reason", "plugins_disabled", "project_root", projectRoot)
			continue
		}
		enabled = append(enabled, dp)
	}
	return enabled
}

// DisabledSetFromConfig builds a set of disabled plugin names from a
// PluginsDisabled slice. Empty entries are ignored. The result is safe for
// nil-set semantics: callers can use `_, ok := disabled[name]` and treat a
// nil/empty map as "nothing disabled".
func DisabledSetFromConfig(names []string) map[string]struct{} {
	if len(names) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(names))
	for _, name := range names {
		if name == "" {
			continue
		}
		out[name] = struct{}{}
	}
	return out
}
