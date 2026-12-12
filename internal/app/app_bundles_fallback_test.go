package app

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

// These tests pin the declared-tool → wired-transport invariant for the CLI
// plugin proxy and MCP bundle catalog:
//
//	every bundle tool a loaded, non-failed plugin explicitly declares resolves
//	to exactly one catalog entry with a live transport — regardless of whether
//	the declaring plugin won any component ownership.
//
// Regression context (quest nil-Transport fix, PR #639): historically the
// example-cloud plugin claimed the interactive `quest` component and won every
// component by precedence, so weft-local owned nothing and the old plugin-level
// owner gate dropped its ENTIRE bundle.tools[]. `quest` — machine-local
// cognitive focus tracking — therefore never received a transport, and the
// bootstrap-built `weft quest` command failed with PROVIDER_UNAVAILABLE
// "no transport". The fix replaced the all-or-nothing owner gate with per-tool
// selection: owner-declared tools keep absolute precedence for their names, and
// a non-owning plugin's tool is wired as the provider of last resort (only when
// its provider is actually booted).
//
// Under the quest provider split (fire-and-forget), interactive `quest` moved to
// host CORE: the cloud plugin declares only a fire-only `quest_events` component
// (capability quest:activity-sink) and weft-local declares neither the quest tool
// nor a quest component. Core registers the interactive quest tool separately and
// wins the name by CoreSourceRank — the per-tool selection logic below is still
// what keeps a booted plugin's uniquely-declared tools wired.

// localPluginReadFile resolves schema_path reads against the real
// plugins/weft-local directory so the canonical manifest's bundle tools load
// their schemas in tests.
func localPluginReadFile(path string) ([]byte, error) {
	return os.ReadFile(filepath.Join("..", "..", "plugins", "weft-local", path))
}

// buildPrecedenceManagerWithSchemas mirrors buildPrecedenceManager but wires
// a ReadFile for the weft-local manifest so schema_path bundle tools survive
// selection (selectBundleTools drops tools whose schema cannot load).
func buildPrecedenceManagerWithSchemas(t *testing.T, local, cloud *plugin.Manifest) *plugin.PluginManager {
	t.Helper()
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: local,
		Source:   plugin.SourceEmbedded,
		ReadFile: localPluginReadFile,
	}, stubTransport{})
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: cloud,
		Source:   plugin.SourceUser,
		ReadFile: fakeReadFile,
	}, stubTransport{})
	return pm
}

// TestSelectActiveBundleTools_NonOwnerDeclaredToolIsWired is the synthetic
// class regression: a plugin that loses every component to a higher-ranked
// plugin must still provide the bundle tools it declares when no owning plugin
// declares the same tool name.
func TestSelectActiveBundleTools_NonOwnerDeclaredToolIsWired(t *testing.T) {
	pm := plugin.NewPluginManager()

	// The embedded plugin declares one component (it will LOSE it to the
	// user-rank plugin below) and a tool nobody else declares.
	embedded := &plugin.Manifest{
		Name: "tool-only",
		Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"patterns": {Enabled: true},
		}),
		Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{
			Name:        "focus",
			Description: "machine-local tool with no cloud surrogate",
			Schema:      inlineSchema(),
		}}},
	}
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: embedded,
		Source:   plugin.SourceEmbedded,
	}, &providerShapeTransport{result: []byte(`{"provider":"tool-only"}`)})

	// The user-rank plugin wins the only component, so "tool-only" owns
	// nothing after Reconcile. It declares an unrelated tool.
	owner := &plugin.Manifest{
		Name: "owner",
		Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"patterns": {Enabled: true},
		}),
		Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{
			Name:        "things",
			Description: "owner tool",
			Schema:      inlineSchema(),
		}}},
	}
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: owner,
		Source:   plugin.SourceUser,
	}, stubTransport{})

	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if owners := pm.ActiveOwnersForComponent("patterns"); len(owners) != 1 || owners[0] != "owner" {
		t.Fatalf("test setup: expected owner to win patterns, got %v", owners)
	}

	selected := SelectActiveBundleTools(pm)
	var focus *ActiveBundleTool
	for i := range selected {
		if selected[i].Name == "focus" {
			focus = &selected[i]
		}
	}
	if focus == nil {
		t.Fatalf("non-owning plugin's tool missing from catalog: %v", toolNamesFromActive(selected))
	}
	if focus.Transport == nil {
		t.Fatal("non-owning plugin's tool selected with nil transport — dispatch would fail PROVIDER_UNAVAILABLE")
	}
	if focus.OwnerPlugin != "tool-only" {
		t.Fatalf("focus tool attributed to %q, want tool-only", focus.OwnerPlugin)
	}
	resp, err := focus.Transport.Send(t.Context(), &plugin.Request{Component: focus.Component, Method: "handle"})
	if err != nil || resp == nil || string(resp.Result) != `{"provider":"tool-only"}` {
		t.Fatalf("admitted fallback could not serve its tool: response=%v error=%v", resp, err)
	}
}

// TestSelectActiveBundleTools_OwnerShadowsNonOwnerSameName pins the
// conservative collision rule: when an owning plugin and a non-owning plugin
// both declare the same tool name, the owner wins even if the non-owner has a
// higher discovery source rank.
func TestSelectActiveBundleTools_OwnerShadowsNonOwnerSameName(t *testing.T) {
	pm := plugin.NewPluginManager()

	owner := &plugin.Manifest{
		Name: "owner",
		Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"storage": {Enabled: true},
		}),
		Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{
			Name:        "items",
			Description: "owner-backed items",
			Schema:      inlineSchema(),
		}}},
	}
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: owner,
		Source:   plugin.SourceUser,
	}, stubTransport{})

	// Project rank outranks user rank, but this plugin owns no components, so
	// its same-named tool must NOT displace the owner's.
	bystander := &plugin.Manifest{
		Name: "bystander",
		Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{
			Name:        "items",
			Description: "non-owner items",
			Schema:      inlineSchema(),
		}}},
	}
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: bystander,
		Source:   plugin.SourceProject,
	}, stubTransport{})

	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	selected := SelectActiveBundleTools(pm)
	count := 0
	for _, bt := range selected {
		if bt.Name != "items" {
			continue
		}
		count++
		if bt.OwnerPlugin != "owner" {
			t.Fatalf("items provided by %q, want component owner to shadow the non-owner", bt.OwnerPlugin)
		}
	}
	if count != 1 {
		t.Fatalf("items selected %d times, want exactly 1", count)
	}
}

// TestSelectActiveBundleTools_FailedPluginContributesNothing ensures the
// last-resort path never wires a tool to a plugin whose process is in
// StateFailed — a dead transport is worse than an honest absence.
func TestSelectActiveBundleTools_FailedPluginContributesNothing(t *testing.T) {
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("broken", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{
			Manifest: &plugin.Manifest{
				Name: "broken",
				Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{
					Name:        "ghost",
					Description: "tool on a failed plugin",
					Schema:      inlineSchema(),
				}}},
			},
			Source: plugin.SourceUser,
		},
		Transport:   stubTransport{},
		State:       plugin.StateFailed,
		ActiveComps: map[string]bool{},
	})

	for _, bt := range SelectActiveBundleTools(pm) {
		if bt.Name == "ghost" {
			t.Fatal("failed plugin's tool must not enter the catalog")
		}
	}
}

// TestSelectActiveBundleTools_LocalNoLongerDeclaresQuest pins the storage
// bounded-context split: interactive quest moved to host CORE (.weft/quest.db,
// internal/quest), so the bundled weft-local plugin NO LONGER declares or serves
// an interactive `quest` bundle tool. The plugin-selected catalog therefore
// contains no `quest` entry — core registers the interactive quest tool
// separately (App.coreBundleTools) and wins the tool name by CoreSourceRank in
// DedupeActiveBundleToolsByOwnerRank, so `weft quest` still resolves, just not
// through this plugin catalog.
//
// This replaces the prior TestSelectActiveBundleTools_QuestServedByLocalInteractiveOwner,
// whose now-false premise — that weft-local owned and served the interactive
// quest component — was inverted when quest ownership was removed from weft-local.
func TestSelectActiveBundleTools_LocalNoLongerDeclaresQuest(t *testing.T) {
	local, cloud := loadCompositionManifests(t)

	// Premise guard: neither the bundled weft-local nor the cloud fire-only sink
	// declares an interactive quest bundle tool anymore.
	for _, bt := range local.Bundle.Tools {
		if bt.Name == "quest" {
			t.Fatalf("weft-local fixture still declares a quest bundle tool; ownership moved to core and it must publish none")
		}
	}
	for _, bt := range cloud.Bundle.Tools {
		if bt.Name == "quest" {
			t.Fatalf("cloud fixture declares a quest bundle tool; the fire-only sink must publish none")
		}
	}

	pm := buildPrecedenceManagerWithSchemas(t, local, cloud)
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	for _, bt := range SelectActiveBundleTools(pm) {
		if bt.Name == "quest" {
			t.Fatalf("plugin catalog unexpectedly contains a quest tool (owner %q); interactive quest is core-owned now", bt.OwnerPlugin)
		}
	}
}

// TestSelectActiveBundleTools_SupersededLocalContributesNothing guards both
// full supersession and a live plugin retained only for a direct protocol.
func TestSelectActiveBundleTools_SupersededLocalContributesNothing(t *testing.T) {
	for _, tt := range []struct {
		name        string
		ownsGitHost bool
	}{
		{"git host retained", true},
		{"fully superseded", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			local, higher := loadCompositionManifests(t)
			higher.Bundle.Tools = toolBundle("higher-tool").Tools
			if !tt.ownsGitHost {
				higher.Components.Set(daemonproto.ComponentGitHost, &plugin.Component{Enabled: true, ProtocolOnly: true})
			}

			pm := buildPrecedenceManagerWithSchemas(t, local, higher)
			if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
			want := []string{}
			if tt.ownsGitHost {
				want = append(want, daemonproto.ComponentGitHost)
			}
			if got := componentsOwnedBy(local.Name, pm.OwnershipSnapshot()); !slices.Equal(got, want) {
				t.Fatalf("local runtime owns %v, want %v", got, want)
			}
			if got := pm.ActiveComponentsFor(local.Name)[daemonproto.ComponentGitHost]; got != tt.ownsGitHost {
				t.Fatalf("local Git host active = %v, want %v", got, tt.ownsGitHost)
			}

			if !slices.ContainsFunc(local.Bundle.Tools, func(tool plugin.BundleTool) bool { return tool.Name == "ping" }) {
				t.Fatal("fixture must declare the unique local ping tool")
			}
			tools := SelectActiveBundleTools(pm)
			if !slices.ContainsFunc(tools, func(tool ActiveBundleTool) bool { return tool.OwnerPlugin == higher.Name }) {
				t.Fatal("catalog dropped the higher-precedence owner's tools")
			}
			for _, tool := range tools {
				if tool.OwnerPlugin == local.Name || tool.Name == "ping" || tool.Name == "quest" {
					t.Errorf("catalog unexpectedly contains %q from %q", tool.Name, tool.OwnerPlugin)
				}
			}
		})
	}
}
