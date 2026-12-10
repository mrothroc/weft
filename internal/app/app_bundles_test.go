package app

import (
	"log/slog"
	"reflect"
	"sort"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// fakeReadFile returns nil for any path; loadBundleTools only consults
// readFile when SchemaPath is set AND inline Schema is missing. The fixtures
// in this file always supply an inline schema so readFile is never invoked.
func fakeReadFile(_ string) ([]byte, error) {
	return nil, nil
}

// inlineSchema is a minimal valid JSON Schema shared across fixtures.
func inlineSchema() map[string]interface{} {
	return map[string]interface{}{"type": "object"}
}

// toolBundle constructs a Bundle declaring a single tool. Deployment mode was
// retired, so there is no activate_when gate — selection is precedence-only.
func toolBundle(name string) *plugin.Bundle {
	return &plugin.Bundle{Tools: []plugin.BundleTool{{
		Name:        name,
		Description: name + " test tool",
		Schema:      inlineSchema(),
	}}}
}

// toolNamesFromMCP extracts and sorts the Definition().Name values from a
// slice of registered MCP tools.
func toolNamesFromMCP(tools []mcp.Tool) []string {
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		def := t.Definition()
		names = append(names, def.Name)
	}
	sort.Strings(names)
	return names
}

func toolNamesFromActive(tools []ActiveBundleTool) []string {
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name)
	}
	sort.Strings(names)
	return names
}

func TestPluginToolOwnership(t *testing.T) {
	manifest := &plugin.Manifest{
		Name: "owner",
		Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"storage":  {Enabled: true},
			"git_host": {Enabled: true, ProtocolOnly: true},
		}),
	}
	for _, tt := range []struct {
		name                   string
		ownership              map[string]string
		wantTools, wantRuntime bool
	}{
		{"tool-bearing", map[string]string{"storage": "owner", "git_host": "owner"}, true, true},
		{"protocol-only", map[string]string{"storage": "other", "git_host": "owner"}, false, true},
		{"fully superseded", map[string]string{"storage": "other", "git_host": "other"}, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tools, runtime := pluginToolOwnership(manifest, tt.ownership); tools != tt.wantTools || runtime != tt.wantRuntime {
				t.Fatalf("tool ownership = %v, runtime ownership = %v; want %v, %v", tools, runtime, tt.wantTools, tt.wantRuntime)
			}
		})
	}
}

// TestPluginOwnsToolSurface_SupersededPluginCannotShadowOwner is the
// load-bearing guard for the owner-gating predicate. Two plugins declare the
// SAME bundle tool name "widgets"; only the higher-precedence plugin owns a
// component, so the other is a superseded zero-component (asset-only) plugin.
// Ownership is computed by a real PluginManager.Reconcile, not hand-fed.
//
// The gating loop mirrors app_bundles.go: register a plugin's bundle.tools[]
// only when pluginToolOwnership reports it owns a tool-bearing component.
// This test is deliberately sensitive to that predicate in BOTH directions:
//
//   - If pluginOwnsToolSurface wrongly ADMITS the superseded plugin
//     (over-broad, e.g. always-true), both plugins register "widgets" and the
//     SECOND RegisterOwned returns the duplicate-tool-handler error — which we
//     assert on directly (the error is no longer discarded).
//   - If it wrongly REJECTS the true owner (over-narrow, e.g. always-false),
//     nobody registers "widgets" and the winner's tool is absent from
//     RegisteredTools().
//
// Restoring the correct predicate leaves exactly one registration owned by the
// component owner. This closes the vacuous-coverage gap where flipping
// pluginToolOwnership left every ownership test green.
func TestPluginOwnsToolSurface_SupersededPluginCannotShadowOwner(t *testing.T) {
	const toolName = "widgets"

	// Higher-precedence owner: declares a real component + the tool.
	owner := &plugin.Manifest{
		Name: "widget-owner",
		Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"storage": {Enabled: true},
		}),
		Bundle: toolBundle(toolName),
	}
	// Superseded asset-only plugin: ZERO components, colliding tool name.
	shadow := &plugin.Manifest{
		Name:       "widget-shadow",
		Components: plugin.NewComponentMap(nil),
		Bundle:     toolBundle(toolName),
	}

	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: owner,
		Source:   plugin.SourceUser,
	}, stubTransport{})
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: shadow,
		Source:   plugin.SourceEmbedded,
	}, stubTransport{})
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	ownership := pm.OwnershipSnapshot()
	// Fixture validity is checked against the RAW ownership map, never via
	// pluginToolOwnership — the predicate is the thing under test, so a
	// mutated predicate must not be able to mask (or preempt) the assertions
	// below. The owner must own the storage component; the shadow must own
	// nothing.
	if ownership["storage"] != "widget-owner" {
		t.Fatalf("fixture broken: expected storage owned by widget-owner, ownership=%v", ownership)
	}
	for comp, o := range ownership {
		if o == "widget-shadow" {
			t.Fatalf("fixture broken: widget-shadow must own zero components, but owns %q (ownership=%v)", comp, ownership)
		}
	}

	// Owner-gated registration, mirroring app_bundles.go. The RegisterOwned
	// error is asserted, NOT discarded: a duplicate here means the predicate
	// admitted a plugin it should have gated out.
	handler := plugin.NewToolsHandler()
	for _, m := range []*plugin.Manifest{owner, shadow} {
		if ownsTools, _ := pluginToolOwnership(m, ownership); !ownsTools {
			continue
		}
		for _, bt := range m.Bundle.Tools {
			if err := handler.RegisterOwned(m.Name, bt.Name, stubToolFunc()); err != nil {
				t.Fatalf("owner-gated registration produced a duplicate handler for %q: %v — pluginToolOwnership admitted a superseded plugin", bt.Name, err)
			}
		}
	}

	// The winner's tool must be registered exactly once, owned by the
	// component owner — never the superseded shadow.
	gotOwner, ok := handler.OwnerOf(toolName)
	if !ok {
		t.Fatalf("tool %q was not registered — pluginToolOwnership rejected the true owner (registered: %v)", toolName, handler.RegisteredTools())
	}
	if gotOwner != "widget-owner" {
		t.Errorf("tool %q owned by %q, want widget-owner (superseded plugin shadowed the owner)", toolName, gotOwner)
	}
}

// TestLoadBundleTools_AllDeclaredToolsRegister locks in the precedence-only
// contract: every declared bundle tool is wired regardless of any (now
// retired) mode concept.
func TestLoadBundleTools_AllDeclaredToolsRegister(t *testing.T) {
	got := loadBundleTools(toolBundle("only-tool"), "some-plugin", fakeReadFile, stubTransport{})
	if names := toolNamesFromMCP(got); len(names) != 1 || names[0] != "only-tool" {
		t.Errorf("loadBundleTools names = %v, want [only-tool]", names)
	}
}

// TestSelectActiveBundleTools_RespectsOwnership verifies tools from every
// component-owning plugin are selected (no mode filtering).
func TestSelectActiveBundleTools_RespectsOwnership(t *testing.T) {
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name: "storage-owner",
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"storage": &plugin.Component{Enabled: true},
			}),
			Bundle: toolBundle("storage-tool"),
		},
		Source: plugin.SourceUser,
	}, stubTransport{})
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name: "surface-owner",
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"patterns": &plugin.Component{Enabled: true},
			}),
			Bundle: toolBundle("surface-tool"),
		},
		Source: plugin.SourceUser,
	}, stubTransport{})
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	got := toolNamesFromActive(SelectActiveBundleTools(pm))
	want := []string{"storage-tool", "surface-tool"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SelectActiveBundleTools names = %v, want %v", got, want)
	}
}

// TestSelectActiveBundleTools_ReturnsSameSetAsLoadOwnerGated verifies the two
// entry points agree on the selected set.
func TestSelectActiveBundleTools_ReturnsSameSetAsLoadOwnerGated(t *testing.T) {
	local, cloud := loadCompositionManifests(t)
	pm := buildPrecedenceManager(t, local, cloud)
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	selected := toolNamesFromActive(SelectActiveBundleTools(pm))
	loaded := toolNamesFromMCP(loadOwnerGatedBundleTools(pm, nil))
	if !reflect.DeepEqual(selected, loaded) {
		t.Fatalf("selected names = %v, loaded names = %v", selected, loaded)
	}
}

// --- MCP catalog dedup tests -----------------------------------------------

// makeActiveTool constructs an ActiveBundleTool with the given name, owner,
// and source rank.
func makeActiveTool(name, pluginName string, rank int) ActiveBundleTool {
	return ActiveBundleTool{
		Name:        name,
		OwnerPlugin: pluginName,
		SourceRank:  rank,
	}
}

// installCapturingSlog swaps slog.Default for one writing to buf, restored at
// t.Cleanup so this test never leaks its handler into sibling tests.
func installCapturingSlog(t *testing.T) *strings.Builder {
	t.Helper()
	var buf strings.Builder
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prior) })
	return &buf
}

// TestDedupeActiveBundleTools_HigherRankWins covers the core precedence rule:
// when three candidates declare the same tool name with project/user/embedded
// sources, only the project-source entry survives.
func TestDedupeActiveBundleTools_HigherRankWins(t *testing.T) {
	embedded := makeActiveTool("tasks", "embedded-plugin", plugin.PluginSourceRank(plugin.SourceEmbedded))
	user := makeActiveTool("tasks", "user-plugin", plugin.PluginSourceRank(plugin.SourceUser))
	project := makeActiveTool("tasks", "project-plugin", plugin.PluginSourceRank(plugin.SourceProject))

	out := DedupeActiveBundleToolsByOwnerRank([]ActiveBundleTool{embedded, user, project})
	if len(out) != 1 {
		t.Fatalf("dedupe produced %d entries, want 1 (project wins)", len(out))
	}
	if out[0].Name != "tasks" {
		t.Errorf("survivor.Name = %q, want %q", out[0].Name, "tasks")
	}
	if out[0].OwnerPlugin != "project-plugin" {
		t.Errorf("survivor.OwnerPlugin = %q, want %q", out[0].OwnerPlugin, "project-plugin")
	}
}

// TestDedupeActiveBundleTools_SameRankSkipsBoth asserts the loud-failure mode:
// two same-rank entries collide, NEITHER survives, and slog records an Error.
func TestDedupeActiveBundleTools_SameRankSkipsBoth(t *testing.T) {
	buf := installCapturingSlog(t)

	a := makeActiveTool("tasks", "user-plugin-a", plugin.PluginSourceRank(plugin.SourceUser))
	b := makeActiveTool("tasks", "user-plugin-b", plugin.PluginSourceRank(plugin.SourceUser))

	out := DedupeActiveBundleToolsByOwnerRank([]ActiveBundleTool{a, b})
	if len(out) != 0 {
		t.Fatalf("dedupe produced %d entries, want 0 (both same-rank entries must be dropped)", len(out))
	}
	logged := buf.String()
	if !strings.Contains(logged, `"level":"ERROR"`) {
		t.Errorf("expected slog Error level for same-rank conflict, log:\n%s", logged)
	}
	if !strings.Contains(logged, `"tool":"tasks"`) {
		t.Errorf("expected slog Error to name the tool, log:\n%s", logged)
	}
	for _, name := range []string{"user-plugin-a", "user-plugin-b"} {
		if !strings.Contains(logged, name) {
			t.Errorf("expected slog Error to mention plugin %q, log:\n%s", name, logged)
		}
	}
}

// TestDedupeActiveBundleTools_NonConflictingNamesAllPass guards the no-op path.
func TestDedupeActiveBundleTools_NonConflictingNamesAllPass(t *testing.T) {
	tasks := makeActiveTool("tasks", "plugin-a", plugin.PluginSourceRank(plugin.SourceUser))
	releases := makeActiveTool("releases", "plugin-b", plugin.PluginSourceRank(plugin.SourceUser))
	epics := makeActiveTool("epics", "plugin-c", plugin.PluginSourceRank(plugin.SourceUser))

	out := DedupeActiveBundleToolsByOwnerRank([]ActiveBundleTool{tasks, releases, epics})
	names := toolNamesFromActive(out)
	want := []string{"epics", "releases", "tasks"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("dedupe produced names=%v, want %v", names, want)
	}
}

// TestLoadOwnerGatedBundleTools_DedupesAcrossPlugins is the end-to-end
// regression: two plugins owning DIFFERENT components declare the same "tasks"
// tool name. Exactly one survives after dedup, owned by the higher-ranked one.
func TestLoadOwnerGatedBundleTools_DedupesAcrossPlugins(t *testing.T) {
	mkManifest := func(name, componentName string) *plugin.Manifest {
		m := &plugin.Manifest{
			Name:      name,
			Version:   "0.1.0",
			Transport: "stdio",
			Binary:    "fake",
		}
		m.Components.Set(componentName, &plugin.Component{Enabled: true})
		m.Bundle = &plugin.Bundle{Tools: []plugin.BundleTool{{
			Name:        "tasks",
			Description: "duplicate name fixture",
			Schema:      inlineSchema(),
		}}}
		return m
	}

	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: mkManifest("embedded-tasks-plugin", "patterns"),
		Source:   plugin.SourceEmbedded,
	}, stubTransport{})
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: mkManifest("user-tasks-plugin", "meta"),
		Source:   plugin.SourceUser,
	}, stubTransport{})

	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	// Verify the loader emits both pre-dedup, proving the dedup step collapses them.
	selected := SelectActiveBundleTools(pm)
	tasksCount := 0
	for _, s := range selected {
		if s.Name == "tasks" {
			tasksCount++
		}
	}
	if tasksCount != 2 {
		t.Fatalf("expected 2 'tasks' entries pre-dedup, got %d (selected=%+v)", tasksCount, selected)
	}

	tools := loadOwnerGatedBundleTools(pm, nil)
	tasksCount = 0
	for _, n := range toolNamesFromMCP(tools) {
		if n == "tasks" {
			tasksCount++
		}
	}
	if tasksCount != 1 {
		t.Fatalf("expected exactly one 'tasks' entry post-dedup, got %d", tasksCount)
	}

	deduped := DedupeActiveBundleToolsByOwnerRank(selected)
	for _, d := range deduped {
		if d.Name == "tasks" && d.OwnerPlugin != "user-tasks-plugin" {
			t.Errorf("survivor for tasks has OwnerPlugin=%q, want %q (higher-rank user-source must win)", d.OwnerPlugin, "user-tasks-plugin")
		}
	}
}

// TestApp_MCPCatalogConsistentWithCLIRouting locks in the AC contract that the
// MCP catalog uses the SAME active plugin registry/ownership source as the CLI
// proxy and component routing.
func TestApp_MCPCatalogConsistentWithCLIRouting(t *testing.T) {
	local, cloud := loadCompositionManifests(t)

	pm := buildPrecedenceManager(t, local, cloud)
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	selected := SelectActiveBundleTools(pm)
	ownership := pm.OwnershipSnapshot()
	for _, s := range selected {
		owner, ok := pm.GetPlugin(s.OwnerPlugin)
		if !ok {
			t.Fatalf("tool %q has unknown owner %q", s.Name, s.OwnerPlugin)
		}
		if ownsTools, _ := pluginToolOwnership(owner.Discovered.Manifest, ownership); !ownsTools {
			t.Errorf("tool=%s owner=%s is in MCP catalog but does not own any tool-bearing component — CLI routing would disagree", s.Name, s.OwnerPlugin)
		}
	}

	tools := loadOwnerGatedBundleTools(pm, nil)
	seen := map[string]int{}
	for _, n := range toolNamesFromMCP(tools) {
		seen[n]++
	}
	for n, count := range seen {
		if count > 1 {
			t.Errorf("catalog has %d entries for tool %q after dedup", count, n)
		}
	}
}
