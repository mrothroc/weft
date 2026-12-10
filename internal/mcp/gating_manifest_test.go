package mcp

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin"
)

// mockTool implements Tool for testing.
type mockTool struct {
	name string
}

func (m mockTool) Definition() gomcp.Tool {
	return gomcp.NewTool(m.name)
}

func (m mockTool) Handle(_ context.Context, _ gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	return nil, nil
}

// weftLocalTestVocab returns a PluginVocabularyMetadata that mirrors the
// production weft-local plugin.yaml action_capabilities. Used by tests that
// need a realistic full manifest without depending on the bundled binary being
// present.
func weftLocalTestVocab() *plugin.PluginVocabularyMetadata {
	return &plugin.PluginVocabularyMetadata{
		ActionCapabilities: map[string]string{
			// code — both actions require review:code (tool hidden in Mode 1)
			"code.review": "review:code",
			"code.status": "review:code",
			// designs
			"designs.list":        "",
			"designs.get":         "",
			"designs.get_by_task": "",
			"designs.create":      "",
			"designs.store":       "",
			"designs.update":      "",
			"designs.delete":      "",
			"designs.review":      "",
			"designs.status":      "",
			// decisions
			"decisions.list":   "",
			"decisions.get":    "",
			"decisions.create": "",
			"decisions.search": "",
			// epics
			"epics.list":   "",
			"epics.get":    "",
			"epics.create": "",
			"epics.update": "",
			"epics.delete": "",
			// journeys
			"journeys.list":   "",
			"journeys.get":    "",
			"journeys.create": "",
			"journeys.update": "",
			"journeys.delete": "",
			// quest — plugin-provided component (mode "*"), always available
			"quest.status":  "",
			"quest.new":     "",
			"quest.side":    "",
			"quest.done":    "",
			"quest.switch":  "",
			"quest.journal": "",
			"quest.lobby":   "",
			// knowledge — always available (local plugin-backed knowledge graph)
			"knowledge.decide":  "",
			"knowledge.search":  "",
			"knowledge.relate":  "",
			"knowledge.context": "",
			"knowledge.history": "",
			// ping
			"ping.status": "",
			"ping.echo":   "",
			// projects
			"projects.list":   "",
			"projects.get":    "",
			"projects.create": "",
			"projects.update": "",
			"projects.delete": "",
			// releases
			"releases.list":          "",
			"releases.get":           "",
			"releases.create":        "",
			"releases.update":        "",
			"releases.delete":        "",
			"releases.archive":       "",
			"releases.unarchive":     "",
			"releases.add_dep":       "",
			"releases.remove_dep":    "",
			"releases.list_deps":     "",
			"releases.review":        "",
			"releases.review_train":  "",
			"releases.review_status": "",
			"releases.health":        "",
			// tasks
			"tasks.list":                  "",
			"tasks.get":                   "",
			"tasks.create":                "",
			"tasks.update":                "",
			"tasks.delete":                "",
			"tasks.claim":                 "",
			"tasks.release":               "",
			"tasks.log_progress":          "",
			"tasks.complete":              "",
			"tasks.list_work_logs":        "",
			"tasks.list_status_history":   "",
			"tasks.list_gate_evaluations": "",
			"tasks.list_queue":            "",
			"tasks.add_dep":               "",
			"tasks.remove_dep":            "",
			"tasks.list_deps":             "",
			"tasks.batch":                 "",
			"tasks.list_escalations":      "",
			"tasks.resolve_escalation":    "",
		},
	}
}

// TestPluginProvidedToolUnwrapsQuestMirror pins that the plugin-provided
// classification sees through the quest mirror decorator.
func TestPluginProvidedToolUnwrapsQuestMirror(t *testing.T) {
	nonCore := NewQuestMirrorTool(NewPluginProxyTool("fixture_plugin", "", nil, nil, "", 0), nil, "s-x")
	if !pluginProvidedTool(nonCore) {
		t.Fatal("quest-mirrored non-core proxy was not reported plugin-provided")
	}
	core := NewQuestMirrorTool(NewPluginProxyTool("fixture_core", "", nil, nil, "", 0, WithCoreOwnedTool()), nil, "s-x")
	if pluginProvidedTool(core) {
		t.Fatal("quest-mirrored core-owned proxy was reported plugin-provided")
	}
}

// === Plugin-derived manifest tests ===

// TestBuildCapabilityGatingManifest_CoreOnlyWhenNoVocab verifies that when no
// plugin vocabulary is provided (nil), only core-owned actions are present.
func TestBuildCapabilityGatingManifest_CoreOnlyWhenNoVocab(t *testing.T) {
	manifest := BuildCapabilityGatingManifest(nil)

	coreActions := []string{
		"auth.login", "auth.logout", "auth.status", "auth.refresh",
		"daemon.enqueue", "daemon.scale", "daemon.status", "daemon.costs", "daemon.models",
		"daemon.list_escalations", "daemon.redispatch", "daemon.worker_liveness",
		"docs.list", "docs.get",
	}
	for _, action := range coreActions {
		if _, ok := manifest[action]; !ok {
			t.Errorf("core action %q missing from nil-vocab manifest", action)
		}
	}

	// Plugin-contributed actions (including the quest component's) must NOT
	// be in the core-only manifest.
	sdlcActions := []string{
		"projects.list", "releases.create", "tasks.claim",
		"designs.review", "epics.list", "journeys.get",
		"code.review", "knowledge.search",
		"quest.status", "quest.new", "quest.side", "quest.done",
		"quest.switch", "quest.journal", "quest.lobby",
	}
	for _, action := range sdlcActions {
		if _, ok := manifest[action]; ok {
			t.Errorf("SDLC action %q must not appear in core-only (nil-vocab) manifest", action)
		}
	}
}

// A core-only host seeds no domain vocabulary and still exposes its own actions.
func TestInitCapabilityGatingManifest_NoPluginVocabulary(t *testing.T) {
	capabilityGatingManifestMu.Lock()
	saved, ready := capabilityGatingManifestCache, capabilityGatingManifestReady
	missing := capabilityVocabularyMissing
	capabilityGatingManifestCache = nil
	capabilityGatingManifestReady = false
	capabilityGatingManifestMu.Unlock()
	defer func() {
		capabilityGatingManifestMu.Lock()
		capabilityGatingManifestCache = saved
		capabilityGatingManifestReady = ready
		capabilityVocabularyMissing = missing
		capabilityGatingManifestMu.Unlock()
	}()
	InitCapabilityGatingManifest(nil)
	got := CapabilityGatingManifest()
	if _, ok := got["daemon.enqueue"]; !ok {
		t.Fatal("core daemon dispatch missing without plugin vocabulary")
	}
	if _, ok := got["tasks.get"]; ok {
		t.Fatal("core-only manifest invented plugin actions")
	}
}

// TestBuildCapabilityGatingManifest_PluginDerivedSDLC verifies that when a
// plugin vocabulary is provided, SDLC actions appear in the manifest and are
// correctly gated.
func TestBuildCapabilityGatingManifest_PluginDerivedSDLC(t *testing.T) {
	manifest := BuildCapabilityGatingManifest(weftLocalTestVocab())

	// Core actions must still be present.
	if _, ok := manifest["auth.login"]; !ok {
		t.Error("core action auth.login must be present in plugin-derived manifest")
	}
	if _, ok := manifest["daemon.status"]; !ok {
		t.Error("core action daemon.status must be present in plugin-derived manifest")
	}

	// Plugin-contributed always-available actions.
	localActions := []string{
		"projects.list", "projects.create",
		"releases.list", "releases.create", "releases.review",
		"tasks.claim", "tasks.complete",
		"designs.list", "designs.review",
		"epics.list", "journeys.get",
	}
	for _, action := range localActions {
		entry, ok := manifest[action]
		if !ok {
			t.Errorf("plugin action %q missing from manifest", action)
			continue
		}
		if entry.RequiredCapability != "" {
			t.Errorf("action %q: RequiredCapability = %q, want empty (always available)", action, entry.RequiredCapability)
		}
	}

	// Gated actions. (knowledge.* is now always-available — see
	// TestCapabilityGatingManifest_LocalActions; code.* remains the gated
	// example because it requires a cloud review provider.)
	gatedActions := map[string]string{
		"code.review": "review:code",
		"code.status": "review:code",
	}
	for action, wantCap := range gatedActions {
		entry, ok := manifest[action]
		if !ok {
			t.Errorf("gated action %q missing from manifest", action)
			continue
		}
		if entry.RequiredCapability != wantCap {
			t.Errorf("action %q: RequiredCapability = %q, want %q", action, entry.RequiredCapability, wantCap)
		}
	}
}

// TestBuildCapabilityGatingManifest_FakePlugin verifies that a non-SDLC plugin
// declaring arbitrary tool actions is gated correctly with zero host code
// change. This is the regression test that a new plugin (e.g., ml.train) can
// declare its capability in its own vocabulary and the host will gate it
// correctly without knowing any domain vocabulary.
func TestBuildCapabilityGatingManifest_FakePlugin(t *testing.T) {
	fakeVocab := &plugin.PluginVocabularyMetadata{
		ActionCapabilities: map[string]string{
			"ml.train":   "ml:gpu",
			"ml.infer":   "",
			"ml.explain": "",
			"data.load":  "",
			"data.save":  "",
		},
	}

	manifest := BuildCapabilityGatingManifest(fakeVocab)

	// Core still present.
	if _, ok := manifest["auth.login"]; !ok {
		t.Error("core action auth.login missing")
	}

	// Plugin-contributed gated action.
	entry, ok := manifest["ml.train"]
	if !ok {
		t.Fatal("ml.train should be in manifest from fake plugin vocab")
	}
	if entry.RequiredCapability != "ml:gpu" {
		t.Errorf("ml.train RequiredCapability = %q, want %q", entry.RequiredCapability, "ml:gpu")
	}

	// Plugin-contributed always-available actions.
	for _, action := range []string{"ml.infer", "data.load", "data.save"} {
		e, ok := manifest[action]
		if !ok {
			t.Errorf("action %q missing from manifest", action)
			continue
		}
		if e.RequiredCapability != "" {
			t.Errorf("action %q should be always-available (empty capability), got %q", action, e.RequiredCapability)
		}
	}

	// SDLC actions must NOT be present (host never hardcodes them).
	for _, action := range []string{"releases.list", "tasks.create", "designs.review"} {
		if _, ok := manifest[action]; ok {
			t.Errorf("SDLC action %q must not appear in fake-plugin manifest; host must not hardcode SDLC names", action)
		}
	}

	// Fake plugin can gate ml.train correctly via CheckGateWithRegistry.
	reg := capability.New()
	if err := CheckGateWithRegistryFromManifest("ml.train", reg, manifest); err == nil {
		t.Error("ml.train with no ml:gpu capability should be gated (error expected)")
	}
	reg.Register(capability.Capability{Name: "ml:gpu", Source: "test"})
	if err := CheckGateWithRegistryFromManifest("ml.train", reg, manifest); err != nil {
		t.Errorf("ml.train with ml:gpu registered should be allowed, got: %v", err)
	}
}

// TestGatingManifest_NoSDLCActionsInSource is a structural guard that verifies
// no hardcoded SDLC action literals remain in gating_manifest.go. If this
// test fails, SDLC vocabulary has leaked back into the host — remove it and
// declare it in plugins/weft-local/plugin.yaml bundle.metadata.action_capabilities
// instead.
func TestGatingManifest_NoSDLCActionsInSource(t *testing.T) {
	// Parse gating_manifest.go as Go source and walk the AST to find
	// string literals that look like "tool.action" SDLC patterns.
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "gating_manifest.go", nil, 0)
	if err != nil {
		t.Fatalf("parse gating_manifest.go: %v", err)
	}

	// SDLC tool name prefixes that must NOT appear as hardcoded string
	// literals in gating_manifest.go. These belong exclusively in the plugin.
	sdlcPrefixes := []string{
		"designs.",
		"epics.",
		"journeys.",
		"releases.",
		"projects.",
		"tasks.",
		"decisions.",
		"ping.",
		"code.review",
		"knowledge.",
	}

	var violations []string
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		// Strip surrounding quotes.
		val := strings.Trim(lit.Value, `"`+"`")
		for _, prefix := range sdlcPrefixes {
			if strings.HasPrefix(val, prefix) {
				pos := fset.Position(lit.Pos())
				violations = append(violations, pos.String()+": "+lit.Value)
			}
		}
		return true
	})

	if len(violations) > 0 {
		t.Fatalf("hardcoded SDLC action literals found in gating_manifest.go — move them to plugins/weft-local/plugin.yaml bundle.metadata.action_capabilities:\n%s",
			strings.Join(violations, "\n"))
	}
}

// === Capability-based gating tests (using weftLocalTestVocab for full manifest) ===

func TestCapabilityGatingManifest_AllActionsListed(t *testing.T) {
	manifest := BuildCapabilityGatingManifest(weftLocalTestVocab())

	// Every tool+action that the gating logic needs to handle must have an entry.
	expectedActions := []string{
		// projects
		"projects.list", "projects.get", "projects.create", "projects.update", "projects.delete",
		// releases (review_status + health were added as the disambiguated
		// replacements for the legacy "status" action).
		"releases.list", "releases.get", "releases.create", "releases.update", "releases.delete",
		"releases.add_dep", "releases.remove_dep", "releases.list_deps", "releases.review",
		"releases.review_status", "releases.health",
		// epics
		"epics.list", "epics.get", "epics.create", "epics.update", "epics.delete",
		// journeys
		"journeys.list", "journeys.get", "journeys.create", "journeys.update", "journeys.delete",
		// tasks
		"tasks.list", "tasks.get", "tasks.create", "tasks.update", "tasks.delete",
		"tasks.add_dep", "tasks.remove_dep", "tasks.list_deps",
		// tasks (additional)
		"tasks.claim", "tasks.release", "tasks.log_progress", "tasks.complete",
		"tasks.list_work_logs", "tasks.list_status_history", "tasks.list_gate_evaluations", "tasks.list_queue", "tasks.batch",
		"tasks.list_escalations", "tasks.resolve_escalation",
		// quest (plugin-derived: weft-local's quest component, mode "*")
		"quest.status", "quest.new", "quest.side", "quest.done",
		"quest.switch", "quest.journal", "quest.lobby",
		// knowledge
		"knowledge.decide", "knowledge.search", "knowledge.relate",
		"knowledge.context", "knowledge.history",
		// designs
		"designs.list", "designs.get", "designs.get_by_task", "designs.create", "designs.store", "designs.update", "designs.delete", "designs.review",
		// code
		"code.review", "code.status",
		// auth (core)
		"auth.login", "auth.logout", "auth.status", "auth.refresh",
		// daemon (core)
		"daemon.enqueue", "daemon.scale", "daemon.status", "daemon.costs", "daemon.models", "daemon.list_escalations", "daemon.redispatch", "daemon.worker_liveness",
		// docs (core)
		"docs.list", "docs.get",
	}

	for _, action := range expectedActions {
		if _, ok := manifest[action]; !ok {
			t.Errorf("action %q is not listed in capability gating manifest", action)
		}
	}
}

func TestGatingManifest_RemovesReleasesStatus(t *testing.T) {
	manifest := BuildCapabilityGatingManifest(weftLocalTestVocab())
	if _, ok := manifest["releases.status"]; ok {
		t.Fatal("releases.status must not be in the capability gating manifest (it was removed as a legacy action)")
	}
}

func TestCapabilityGatingManifest_CapabilityRequiredActions(t *testing.T) {
	manifest := BuildCapabilityGatingManifest(weftLocalTestVocab())

	// Actions that require a capability. (knowledge.* moved to the
	// always-available set when the local plugin-backed knowledge graph was
	// exposed in local mode; code.* remains gated on the cloud review provider.)
	capActions := map[string]string{
		"code.review": "review:code",
		"code.status": "review:code",
	}

	for action, wantCap := range capActions {
		entry, ok := manifest[action]
		if !ok {
			t.Fatalf("action %q not in capability manifest", action)
		}
		if entry.RequiredCapability != wantCap {
			t.Errorf("action %q: RequiredCapability = %q, want %q",
				action, entry.RequiredCapability, wantCap)
		}
	}
}

func TestCapabilityGatingManifest_LocalActions(t *testing.T) {
	manifest := BuildCapabilityGatingManifest(weftLocalTestVocab())

	// All local actions should have empty RequiredCapability.
	localActions := []string{
		"projects.list", "projects.get", "projects.create",
		"tasks.list", "tasks.claim", "tasks.complete",
		"designs.list", "designs.review",
		"auth.login", "auth.status",
		"quest.status", "quest.new",
		"daemon.status",
		"docs.list", "docs.get",
		// knowledge is now local plugin-backed and always available.
		"knowledge.decide", "knowledge.search", "knowledge.relate",
		"knowledge.context", "knowledge.history",
	}

	for _, action := range localActions {
		entry, ok := manifest[action]
		if !ok {
			t.Fatalf("action %q not in capability manifest", action)
		}
		if entry.RequiredCapability != "" {
			t.Errorf("action %q: RequiredCapability = %q, want empty (always available)",
				action, entry.RequiredCapability)
		}
	}
}

// TestCapabilityGatingManifest_Cached verifies that CapabilityGatingManifest
// returns the same backing map across calls (process-level cache). TestMain
// seeds the manifest before any test runs, so this test simply verifies
// pointer identity and non-empty content.
func TestCapabilityGatingManifest_Cached(t *testing.T) {
	first := CapabilityGatingManifest()
	second := CapabilityGatingManifest()
	// reflect.Value.Pointer() on a map returns the backing hmap address,
	// stable across reads of the same map. Equal pointers prove the
	// cache returned the SAME map instance, not just two maps with the
	// same keys.
	firstPtr := reflect.ValueOf(first).Pointer()
	secondPtr := reflect.ValueOf(second).Pointer()
	if firstPtr != secondPtr {
		t.Fatalf("CapabilityGatingManifest returned distinct map instances (first=%#x second=%#x); the cache regressed", firstPtr, secondPtr)
	}
	// Sanity: the cached map MUST be non-empty.
	if len(first) == 0 {
		t.Fatal("CapabilityGatingManifest returned an empty map; expected non-empty entries")
	}
}

func TestCheckGateWithRegistry_NoCapabilityRequired(t *testing.T) {
	// TestMain seeded with weftLocalTestVocab.
	reg := capability.New()

	// Local actions should pass with an empty registry.
	localActions := []string{
		"projects.list", "tasks.create", "designs.review",
		"auth.login", "quest.status",
	}
	for _, key := range localActions {
		name, action, _ := strings.Cut(key, ".")
		if err := CheckGateWithRegistry(mockTool{name: name}, action, reg); err != nil {
			t.Errorf("CheckGateWithRegistry(%q, empty) = %v, want nil", key, err)
		}
	}
}

func TestCheckGateWithRegistry_CapabilityMissing(t *testing.T) {
	// TestMain seeded with weftLocalTestVocab.
	reg := capability.New()

	// Gated actions should fail with empty registry.
	gatedActions := []string{
		"code.review", "code.status",
	}
	for _, key := range gatedActions {
		name, action, _ := strings.Cut(key, ".")
		err := CheckGateWithRegistry(mockTool{name: name}, action, reg)
		if err == nil {
			t.Errorf("CheckGateWithRegistry(%q, empty) = nil, want error", key)
		}
	}
}

func TestCheckGateWithRegistry_CapabilityPresent(t *testing.T) {
	// TestMain seeded with weftLocalTestVocab.
	reg := capability.New()
	reg.Register(capability.Capability{
		Name:     "review:code",
		Category: capability.Review,
		Trust:    capability.TrustCloud,
		Source:   "test-plugin",
	})
	// code.review should now pass.
	if err := CheckGateWithRegistry(mockTool{name: "code"}, "review", reg); err != nil {
		t.Errorf("CheckGateWithRegistry(code.review) = %v, want nil", err)
	}
	// knowledge.decide is always-available (local plugin-backed) — it must pass
	// regardless of which capabilities are registered.
	if err := CheckGateWithRegistry(mockTool{name: "knowledge"}, "decide", reg); err != nil {
		t.Errorf("CheckGateWithRegistry(knowledge.decide) = %v, want nil (always available)", err)
	}
}

func TestCheckGateWithRegistry_UnknownAction(t *testing.T) {
	reg := capability.New()

	// Unknown actions default to allowed.
	if err := CheckGateWithRegistry(mockTool{name: "unknown"}, "action", reg); err != nil {
		t.Errorf("CheckGateWithRegistry(unknown.action) = %v, want nil", err)
	}
}

func TestCheckGate_NoOp(t *testing.T) {
	// CheckGate is a deprecated no-op. It should always return nil.
	if err := CheckGate("code.review"); err != nil {
		t.Errorf("CheckGate(code.review) = %v, want nil (no-op)", err)
	}
	if err := CheckGate("unknown.action"); err != nil {
		t.Errorf("CheckGate(unknown.action) = %v, want nil (no-op)", err)
	}
}

func TestToolsForCapabilities_EmptyRegistry(t *testing.T) {
	allTools := []Tool{
		mockTool{name: "projects"},
		mockTool{name: "releases"},
		mockTool{name: "epics"},
		mockTool{name: "journeys"},
		mockTool{name: "tasks"},
		mockTool{name: "designs"},
		mockTool{name: "quest"},
		mockTool{name: "auth"},
		mockTool{name: "code"},
		mockTool{name: "knowledge"},
		mockTool{name: "daemon"},
		mockTool{name: "docs"},
	}

	// TestMain seeded with weftLocalTestVocab; no reset needed here.
	reg := capability.New()
	visible := ToolsForCapabilities(allTools, reg)

	visibleNames := make(map[string]bool)
	for _, tool := range visible {
		visibleNames[tool.Definition().Name] = true
	}

	// With weft-local's declared action_capabilities:
	// - "code" is HIDDEN: ALL its actions (review + status) require review:code.
	// - "knowledge" is VISIBLE: it is local plugin-backed, so all its actions
	//   (decide/search/relate/context/history) are always-available.
	// All other tools are visible (some or all actions are always-available).
	excluded := map[string]bool{"code": true}
	for name := range excluded {
		if visibleNames[name] {
			t.Errorf("tool %q should not be visible with empty registry (all actions gated)", name)
		}
	}
	// Every other tool in the fixture catalog must be visible. The included
	// set is derived from allTools (catalog minus excluded) rather than a
	// second hard-coded list, so a tool added to the fixture is asserted
	// automatically and the two lists cannot drift (R3 D6).
	wantVisible := 0
	for _, tool := range allTools {
		name := tool.Definition().Name
		if excluded[name] {
			continue
		}
		wantVisible++
		if !visibleNames[name] {
			t.Errorf("tool %q should be visible with empty registry", name)
		}
	}
	if len(visible) != wantVisible {
		t.Errorf("empty registry: got %d tools, want %d", len(visible), wantVisible)
		t.Logf("visible: %v", visibleNames)
	}
}

func TestToolsForCapabilities_WithSomeCapabilities(t *testing.T) {
	allTools := []Tool{
		mockTool{name: "projects"},
		mockTool{name: "code"},
		mockTool{name: "knowledge"},
	}

	// TestMain seeded with weftLocalTestVocab; no reset needed here.
	reg := capability.New()
	reg.Register(capability.Capability{
		Name:   "review:code",
		Source: "test",
	})

	visible := ToolsForCapabilities(allTools, reg)

	visibleNames := make(map[string]bool)
	for _, tool := range visible {
		visibleNames[tool.Definition().Name] = true
	}

	// projects (always-available), code (visible because review:code IS registered),
	// knowledge (always-available — local plugin-backed). All three visible.
	if len(visible) != 3 {
		t.Errorf("got %d tools, want 3", len(visible))
		t.Logf("visible: %v", visibleNames)
	}
	for _, included := range []string{"projects", "code", "knowledge"} {
		if !visibleNames[included] {
			t.Errorf("tool %q should be visible", included)
		}
	}
}

func TestToolsForCapabilities_AllCapabilities(t *testing.T) {
	allTools := []Tool{
		mockTool{name: "projects"},
		mockTool{name: "code"},
		mockTool{name: "knowledge"},
	}

	// TestMain seeded with weftLocalTestVocab; no reset needed here.
	reg := capability.New()
	for _, capName := range []string{"review:code", "knowledge:cloud"} {
		reg.Register(capability.Capability{Name: capName, Source: "test"})
	}

	visible := ToolsForCapabilities(allTools, reg)
	if len(visible) != 3 {
		t.Errorf("all capabilities: got %d tools, want 3", len(visible))
	}
}

func TestToolsForCapabilities_UnknownTool(t *testing.T) {
	allTools := []Tool{
		mockTool{name: "unknown_tool"},
	}

	reg := capability.New()
	visible := ToolsForCapabilities(allTools, reg)

	if len(visible) != 1 {
		t.Errorf("unknown tool should be visible by default, got %d", len(visible))
	}
}

// --- FilteredDefinitionByCapabilities tests ---

// mockToolWithActions creates a tool definition with an action enum.
type mockToolWithActions struct {
	name    string
	actions []string
}

func (m mockToolWithActions) Definition() gomcp.Tool {
	return gomcp.NewTool(m.name,
		gomcp.WithString("action",
			gomcp.Required(),
			gomcp.Enum(m.actions...),
		),
	)
}

func (m mockToolWithActions) Handle(_ context.Context, _ gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	return nil, nil
}

// extractEnumFromDef extracts the action enum strings from a tool definition.
// Handles both []string (from gomcp.Enum) and []interface{} (after filtering).
func extractEnumFromDef(t *testing.T, def gomcp.Tool) []string {
	t.Helper()
	actionProp, ok := def.InputSchema.Properties["action"]
	if !ok {
		return nil
	}
	actionMap, ok := actionProp.(map[string]interface{})
	if !ok {
		t.Fatal("action property is not map[string]interface{}")
	}
	enumRaw, ok := actionMap["enum"]
	if !ok {
		return nil
	}
	switch e := enumRaw.(type) {
	case []string:
		return e
	case []interface{}:
		var result []string
		for _, v := range e {
			if s, ok := v.(string); ok {
				result = append(result, s)
			}
		}
		return result
	default:
		t.Fatalf("enum is unexpected type %T", enumRaw)
		return nil
	}
}

// TestAdvertisingMatchesCallability pins that the advertised action set equals
// the set CheckGateWithRegistry allows, in both vocabulary states. Missing
// vocabulary hides non-core tools; core-owned tools are unaffected.
func TestAdvertisingMatchesCallability(t *testing.T) {
	cases := []struct {
		name  string
		vocab *plugin.PluginVocabularyMetadata
	}{
		{"vocabulary_present", weftLocalTestVocab()},
		{"vocabulary_missing", nil},
	}
	for _, sc := range cases {
		t.Run(sc.name, func(t *testing.T) {
			capabilityGatingManifestMu.Lock()
			priorReady, priorCache, priorMissing := capabilityGatingManifestReady, capabilityGatingManifestCache, capabilityVocabularyMissing
			capabilityGatingManifestReady = false
			capabilityGatingManifestMu.Unlock()
			t.Cleanup(func() {
				capabilityGatingManifestMu.Lock()
				capabilityGatingManifestReady, capabilityGatingManifestCache, capabilityVocabularyMissing = priorReady, priorCache, priorMissing
				capabilityGatingManifestMu.Unlock()
			})
			InitCapabilityGatingManifest(sc.vocab)
			reg := capability.New()
			fixtures := []struct {
				name    string
				actions []string
				tool    Tool
			}{
				{"tasks", []string{"list", "get"}, mockToolWithActions{name: "tasks", actions: []string{"list", "get"}}},
				{"daemon", []string{"enqueue", "status"}, mockToolWithActions{name: "daemon", actions: []string{"enqueue", "status"}}},
			}
			for _, fx := range fixtures {
				advertised := map[string]bool{}
				for _, action := range extractEnumFromDef(t, FilteredDefinitionByCapabilities(fx.tool, reg)) {
					advertised[action] = true
				}
				visible := len(ToolsForCapabilities([]Tool{fx.tool}, reg)) == 1
				anyCallable := false
				for _, action := range fx.actions {
					callable := CheckGateWithRegistry(fx.tool, action, reg) == nil
					if advertised[action] != callable {
						t.Errorf("%s.%s advertised=%v callable=%v", fx.name, action, advertised[action], callable)
					}
					anyCallable = anyCallable || callable
				}
				if visible != anyCallable {
					t.Errorf("%s visible=%v anyCallable=%v", fx.name, visible, anyCallable)
				}
			}
		})
	}
}

func TestFilteredDefinitionByCapabilities_DesignsAllActions(t *testing.T) {
	// TestMain seeded with weftLocalTestVocab; no reset needed here.
	tool := mockToolWithActions{
		name:    "designs",
		actions: []string{"list", "get", "create", "update", "delete", "review"},
	}

	reg := capability.New() // empty — all designs actions are local
	def := FilteredDefinitionByCapabilities(tool, reg)
	actions := extractEnumFromDef(t, def)

	if len(actions) != 6 {
		t.Errorf("got %d actions, want 6", len(actions))
	}
}

func TestFilteredDefinitionByCapabilities_KnowledgeAlwaysAvailable(t *testing.T) {
	// knowledge.* is local plugin-backed and always available: no action is
	// filtered out, even with an empty capability registry.
	// TestMain seeded with weftLocalTestVocab; no reset needed here.
	tool := mockToolWithActions{
		name:    "knowledge",
		actions: []string{"decide", "search", "relate", "context", "history"},
	}

	reg := capability.New() // empty — knowledge needs no capability
	def := FilteredDefinitionByCapabilities(tool, reg)
	actions := extractEnumFromDef(t, def)

	if len(actions) != 5 {
		t.Errorf("got %d actions, want 5 (knowledge is always available, nothing filtered)", len(actions))
	}
}

func TestFilteredDefinitionByCapabilities_CodeFilteredWithoutCapability(t *testing.T) {
	// code.* requires review:code; without it, both actions are filtered out.
	// This exercises the same enum-filtering machinery that knowledge.* used to
	// before it was un-gated.
	// TestMain seeded with weftLocalTestVocab; no reset needed here.
	tool := mockToolWithActions{
		name:    "code",
		actions: []string{"review", "status"},
	}

	reg := capability.New() // empty — review:code not registered
	def := FilteredDefinitionByCapabilities(tool, reg)
	if got := extractEnumFromDef(t, def); len(got) != 0 {
		t.Errorf("review:code absent: got %d actions, want 0 (all gated out); got %v", len(got), got)
	}

	reg.Register(capability.Capability{Name: "review:code", Source: "test"})
	withCap := FilteredDefinitionByCapabilities(tool, reg)
	if got := extractEnumFromDef(t, withCap); len(got) != 2 {
		t.Errorf("review:code present: got %d actions, want 2; got %v", len(got), got)
	}
}

func TestFilteredDefinitionByCapabilities_NoActionProperty(t *testing.T) {
	tool := mockTool{name: "simple"}
	reg := capability.New()
	def := FilteredDefinitionByCapabilities(tool, reg)
	if def.Name != "simple" {
		t.Errorf("name = %q, want %q", def.Name, "simple")
	}
}

func TestFilteredDefinitionByCapabilities_GatedActionsFilteredByCapability(t *testing.T) {
	// TestMain seeded with weftLocalTestVocab; no reset needed here.

	// code actions are gated on review:code. When that capability is NOT
	// registered, all gated actions are filtered out of the enum; when it IS
	// registered, they are kept.
	tool := mockToolWithActions{
		name:    "code",
		actions: []string{"review", "status"},
	}

	// Capability absent: every code action is gated out.
	emptyReg := capability.New()
	emptyDef := FilteredDefinitionByCapabilities(tool, emptyReg)
	if got := extractEnumFromDef(t, emptyDef); len(got) != 0 {
		t.Errorf("review:code absent: got %d actions, want 0 (all gated out); got %v", len(got), got)
	}

	// Capability present: every code action is retained.
	reg := capability.New()
	reg.Register(capability.Capability{Name: "review:code", Source: "test"})
	def := FilteredDefinitionByCapabilities(tool, reg)
	if got := extractEnumFromDef(t, def); len(got) != 2 {
		t.Errorf("review:code present: got %d actions, want 2; got %v", len(got), got)
	}
}

// TestGatingManifest_IncludesNewReleasesActions is a positive assertion that
// both disambiguated release-actions (review_status and health) are present
// in the plugin-derived manifest AND configured as always-available.
func TestGatingManifest_IncludesNewReleasesActions(t *testing.T) {
	manifest := BuildCapabilityGatingManifest(weftLocalTestVocab())

	for _, action := range []string{"releases.review_status", "releases.health"} {
		entry, ok := manifest[action]
		if !ok {
			t.Errorf("manifest missing %q (an earlier rename should have added it)", action)
			continue
		}
		if entry.RequiredCapability != "" {
			t.Errorf("manifest entry for %q: RequiredCapability = %q, want empty (capLocal — no capability required)",
				action, entry.RequiredCapability)
		}
	}
}
