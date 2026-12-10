package pluginserver

import (
	"fmt"
	"reflect"
	"sort"
	"testing"

	"gopkg.in/yaml.v3"
	manifestplugin "wefthq.dev/weft/internal/plugin"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

const (
	divergenceCatalogOnly  = "catalog_only"
	divergenceManifestOnly = "manifest_only"
)

type catalogManifestDivergence struct {
	Tool      string
	Action    string
	Direction string
}

// All previously-parked manifest/catalog divergences have been reconciled:
//   - designs.store: now declared in plugin.yaml (top-level actions +
//     action_capabilities), schema enum/branch, and the internal/mcp gating
//     fixture, matching the existing bridge route + create-alias handler.
//   - releases.review_train: now registered in the bridge route catalog,
//     matching its existing handler + manifest/schema/fixture declarations.
//   - releases.status: removed from the manifest as a phantom legacy action
//     (no handler, not in the schema enum); the real status surface is the
//     host-routed releases.review_status / releases.health pair.
//   - releases.review_status and releases.health: intentionally declared in
//     the manifest/action-capabilities as host-routed actions; they are answered
//     by internal/mcp and never forwarded to the plugin bridge catalog.
//
// The map only tracks documented host-routed manifest-only actions; all
// plugin-bridge-routed actions must match exactly.
var knownCatalogManifestDivergences = map[catalogManifestDivergence]string{
	{Tool: "releases", Action: "review_status", Direction: divergenceManifestOnly}: "host-routed via internal/mcp's ReviewTracker; never forwarded to the weft-local plugin's own bridge",
	{Tool: "releases", Action: "health", Direction: divergenceManifestOnly}:        "host-routed via internal/mcp; release-health rollup answered by the host, never forwarded to the weft-local plugin's own bridge",
}

func TestEmbeddedToolCatalog_MatchesManifest(t *testing.T) {
	t.Parallel()
	manifestTools := manifestDeclaredToolActions(t)
	catalog := embeddedToolCatalog()
	usedDivergences := map[catalogManifestDivergence]bool{}

	for tool, actions := range catalog {
		declared, ok := manifestTools[tool]
		if !ok {
			t.Fatalf("embedded catalog registers %q, but plugin.yaml does not declare it", tool)
		}

		declaredActions := stringSet(declared)
		for _, action := range actions {
			if !declaredActions[action] {
				if isKnownDivergence(usedDivergences, tool, action, divergenceCatalogOnly) {
					continue
				}
				t.Errorf("embedded catalog registers %s.%s, but plugin.yaml does not declare that action", tool, action)
			}
		}
	}

	for tool, declared := range manifestTools {
		actions, ok := catalog[tool]
		if !ok {
			continue
		}

		catalogActions := stringSet(actions)
		for _, action := range declared {
			if !catalogActions[action] {
				if isKnownDivergence(usedDivergences, tool, action, divergenceManifestOnly) {
					continue
				}
				t.Errorf("plugin.yaml declares %s.%s, but embedded catalog does not register it", tool, action)
			}
		}
	}

	toolsHandleOnly := map[string]bool{
		"ping":   true,
		"export": true,
		"import": true,
	}
	var withoutDirectRoute []string
	for tool := range manifestTools {
		if _, ok := catalog[tool]; !ok {
			withoutDirectRoute = append(withoutDirectRoute, tool)
		}
	}
	sort.Strings(withoutDirectRoute)
	if !reflect.DeepEqual(withoutDirectRoute, sortedKeys(toolsHandleOnly)) {
		t.Fatalf("manifest tools without direct bridge route = %v, want %v", withoutDirectRoute, sortedKeys(toolsHandleOnly))
	}

	for divergence := range knownCatalogManifestDivergences {
		if !usedDivergences[divergence] {
			t.Errorf("known catalog/manifest divergence was not exercised: %s", formatDivergence(divergence))
		}
	}
}

func TestRegisterPluginHandlers_RegistersCatalog(t *testing.T) {
	t.Parallel()
	registry := NewRegistry()
	components := RegisterPluginHandlers(registry, nil)
	wantComponents := sortedKeysFromSliceMap(embeddedToolCatalog())
	if !reflect.DeepEqual(components, wantComponents) {
		t.Fatalf("components = %v, want %v", components, wantComponents)
	}

	registry.mu.RLock()
	defer registry.mu.RUnlock()
	for component, actions := range embeddedToolCatalog() {
		for _, action := range actions {
			if _, ok := registry.handlers[key(component, action)]; !ok {
				t.Errorf("missing registered handler for %s.%s", component, action)
			}
		}
	}
}

func manifestDeclaredToolActions(t *testing.T) map[string][]string {
	t.Helper()

	manifest, err := manifestplugin.ParseManifest(weftlocal.ManifestYAML)
	if err != nil {
		t.Fatalf("ParseManifest(ManifestYAML): %v", err)
	}

	var raw struct {
		Tools []manifestplugin.ToolDecl `yaml:"tools"`
	}
	if err := yaml.Unmarshal(weftlocal.ManifestYAML, &raw); err != nil {
		t.Fatalf("unmarshal plugin.yaml tools: %v", err)
	}

	tools := make(map[string][]string, len(raw.Tools)+1)
	for _, tool := range raw.Tools {
		tools[tool.Name] = append([]string(nil), tool.Actions...)
	}

	if daemon := manifest.Components.Get("daemon"); daemon != nil {
		if actions := stringSliceFromConfig(daemon.Config["actions"]); len(actions) > 0 {
			tools["daemon"] = actions
		}
	}

	return tools
}

func stringSliceFromConfig(v any) []string {
	switch raw := v.(type) {
	case []string:
		return append([]string(nil), raw...)
	case []any:
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			s, ok := item.(string)
			if !ok {
				continue
			}
			out = append(out, s)
		}
		return out
	default:
		return nil
	}
}

func stringSet(items []string) map[string]bool {
	set := make(map[string]bool, len(items))
	for _, item := range items {
		set[item] = true
	}
	return set
}

func isKnownDivergence(used map[catalogManifestDivergence]bool, tool, action, direction string) bool {
	divergence := catalogManifestDivergence{Tool: tool, Action: action, Direction: direction}
	if _, ok := knownCatalogManifestDivergences[divergence]; !ok {
		return false
	}
	used[divergence] = true
	return true
}

func formatDivergence(d catalogManifestDivergence) string {
	return fmt.Sprintf("%s.%s (%s): %s", d.Tool, d.Action, d.Direction, knownCatalogManifestDivergences[d])
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedKeysFromSliceMap(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
