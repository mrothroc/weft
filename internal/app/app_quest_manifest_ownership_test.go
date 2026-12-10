package app

import (
	"path/filepath"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

// questActivitySinkCapability is the capability the cloud plugin advertises for
// its fire-and-forget quest activity sink (the mirror target). Under KB decision
// e8053dc0 (Option 1) interactive quest is core-owned and served in-process; the
// cloud plugin only sinks activity events for the dashboard feed and publishes
// NO interactive `quest` bundle tool.
const questActivitySinkCapability = "quest:activity-sink"

// manifestDeclaresQuestBundleTool reports whether a manifest's bundle.tools[]
// declares a tool named "quest".
func manifestDeclaresQuestBundleTool(m *plugin.Manifest) bool {
	if m == nil || m.Bundle == nil {
		return false
	}
	for _, bt := range m.Bundle.Tools {
		if bt.Name == coreQuestToolName {
			return true
		}
	}
	return false
}

// manifestDeclaresCapability reports whether any component in the manifest
// declares a capability with the given name.
func manifestDeclaresCapability(m *plugin.Manifest, capName string) bool {
	for _, comp := range declaredComponents(m) {
		c := manifestComponent(m, comp)
		if c == nil {
			continue
		}
		for _, capDecl := range c.Capabilities {
			if capDecl.Name == capName {
				return true
			}
		}
	}
	return false
}

// countQuestTools returns the number of ActiveBundleTool entries named "quest"
// and the OwnerPlugin of the last such entry (meaningful when count == 1).
func countQuestTools(tools []ActiveBundleTool) (count int, owner string) {
	for _, t := range tools {
		if t.Name == coreQuestToolName {
			count++
			owner = t.OwnerPlugin
		}
	}
	return count, owner
}

// TestCloudManifest_QuestToolResolvesToCore is the Option-1 (KB decision
// e8053dc0) regression lock. With BOTH the real weft-local manifest and the
// installed cloud manifest loaded, the interactive `quest` tool must resolve to
// the core-owned provider (OwnerPlugin=="core"), and the cloud plugin must
// contribute ONLY the quest:activity-sink capability — never an interactive
// `quest` bundle tool.
//
// This pins the fire-and-forget contract two ways:
//   - The cloud plugin must not claim the `quest` tool (which would re-break the
//     tool-name collision the core-ownership generation resolved and make
//     `weft quest` route to a fire-only sink that can't serve interactive quest).
//   - Core must WIN the tool through the same real pipeline the composition root
//     runs (SelectActiveBundleTools -> mergeCoreBundleTools ->
//     DedupeActiveBundleToolsByOwnerRank), not merely a synthetic two-element
//     dedup (that narrower guard is TestCoreQuestToolWinsDedup).
func TestCloudManifest_QuestToolResolvesToCore(t *testing.T) {
	local, cloud := loadCompositionManifests(t)

	t.Run("cloud_declares_sink_not_tool", func(t *testing.T) {
		if manifestDeclaresQuestBundleTool(cloud) {
			t.Fatal("cloud manifest declares a `quest` bundle tool — Option 1 (KB e8053dc0) forbids the cloud plugin from claiming the interactive quest tool; it must advertise the quest:activity-sink only")
		}
		if !manifestDeclaresCapability(cloud, questActivitySinkCapability) {
			t.Fatalf("cloud manifest does not declare the %q capability — the quest activity sink (mirror target) is missing or renamed", questActivitySinkCapability)
		}
	})

	t.Run("local_declares_no_quest_tool", func(t *testing.T) {
		// Quest moved to core; weft-local no longer declares a quest tool or a
		// quest component. Core is the sole quest provider.
		if manifestDeclaresQuestBundleTool(local) {
			t.Fatal("weft-local manifest declares a `quest` bundle tool — quest is core-owned now; a weft-local quest tool would be a stale duplicate")
		}
	})

	pm := buildPrecedenceManager(t, local, cloud)
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	selected := SelectActiveBundleTools(pm)

	t.Run("no_plugin_contributes_quest_tool", func(t *testing.T) {
		if n, owner := countQuestTools(selected); n != 0 {
			t.Fatalf("SelectActiveBundleTools returned %d `quest` tool(s) (owner=%q) from the plugin manifests — neither weft-local nor the cloud plugin should contribute an interactive quest tool", n, owner)
		}
	})

	// Build the real core quest tool (CoreSourceRank) and run the same
	// merge+dedup pipeline the composition root uses.
	coreQuest, backend, err := buildCoreQuestBundleTool(filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatalf("buildCoreQuestBundleTool: %v", err)
	}
	t.Cleanup(func() { _ = backend.close() })
	if coreQuest.OwnerPlugin != "core" || coreQuest.SourceRank != CoreSourceRank {
		t.Fatalf("core quest tool has OwnerPlugin=%q rank=%d, want core/%d", coreQuest.OwnerPlugin, coreQuest.SourceRank, CoreSourceRank)
	}

	t.Run("core_wins_resolution_with_cloud_loaded", func(t *testing.T) {
		merged := mergeCoreBundleTools(selected, []ActiveBundleTool{coreQuest})
		deduped := DedupeActiveBundleToolsByOwnerRank(merged)
		n, owner := countQuestTools(deduped)
		if n != 1 {
			t.Fatalf("expected exactly 1 `quest` tool after dedup with the cloud manifest loaded, got %d", n)
		}
		if owner != "core" {
			t.Fatalf("resolved `quest` tool OwnerPlugin = %q, want \"core\"", owner)
		}
	})

	t.Run("core_beats_hypothetical_plugin_quest", func(t *testing.T) {
		// Regression guard: even if a future plugin re-declares a `quest` bundle
		// tool at the highest plugin source rank (project), core
		// (CoreSourceRank=100) must still win so `weft quest` never silently
		// routes to a plugin.
		pluginQuest := ActiveBundleTool{
			Name:        coreQuestToolName,
			OwnerPlugin: "some-project-plugin",
			SourceRank:  plugin.PluginSourceRank(plugin.SourceProject),
		}
		withPlugin := append(append([]ActiveBundleTool{}, selected...), pluginQuest)
		deduped := DedupeActiveBundleToolsByOwnerRank(mergeCoreBundleTools(withPlugin, []ActiveBundleTool{coreQuest}))
		n, owner := countQuestTools(deduped)
		if n != 1 || owner != "core" {
			t.Fatalf("with a hypothetical project-plugin quest present, resolved to %d `quest` tool(s) owner=%q, want 1 owner=core", n, owner)
		}
	})
}
