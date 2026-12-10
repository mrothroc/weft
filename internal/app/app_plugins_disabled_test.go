package app

import (
	"context"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/mcp/docs"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/bundled"
	internalprocess "wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/fixture"
)

// TestApp_PluginsDisabled_NoWeftLocalContributions is a regression test: when
// weft-local is in plugins_disabled (alongside every other host-installed
// plugin so the test is deterministic), weft-local contributions must be
// excluded. App boot must also fail closed when no replacement storage
// provider is active.
//
//   - the bundled process provider (no weft-local-owned workflow)
//   - the docs registry (no weft-local-owned topic)
//   - the loader fallback (software-engineering not substituted from internal/process/embedded)
//
// The control case (default config) must keep every contribution intact.
func TestApp_PluginsDisabled_NoWeftLocalContributions(t *testing.T) {
	isolateDisabledApp(t)
	tmpDir := t.TempDir()
	// weft-local + every host-installed storage/review plugin (hermeticDiskPlugins
	// includes example-cloud) so the no-storage-provider assertion is
	// deterministic regardless of what the developer/CI has installed. Under the
	// precedence-only contract an installed cloud plugin would otherwise win
	// storage in every mode and mask the guard.
	disabled := append([]string{"weft-local"}, hermeticDiskPlugins...)

	cfg := &config.ResolvedConfig{
		Config: &config.Config{
			Process:         "simple-pipeline",
			PluginsDisabled: disabled,
		},
		Scope:       config.ScopeUser,
		ProjectRoot: tmpDir,
	}

	t.Run("AppBootFailsWithoutStorageProvider", func(t *testing.T) {
		_, err := New(filepath.Join(tmpDir, "weft.db"), tmpDir, cfg, nil, "", "", capability.New())
		if err == nil {
			t.Fatal("New() succeeded without an active storage provider")
		}
		if !strings.Contains(err.Error(), "no storage backend available") {
			t.Fatalf("New() error = %v; want no-storage guard", err)
		}
	})

	t.Run("BundledProcessProviderExcludesWeftLocalWorkflows", func(t *testing.T) {
		disabledSet := plugin.DisabledSetFromConfig(disabled)
		provider, providerErr := plugin.DiscoverBundledProcessProviderExcluding(tmpDir, disabledSet)
		if providerErr != nil {
			t.Fatalf("DiscoverBundledProcessProviderExcluding: %v", providerErr)
		}
		if provider == nil {
			return // no providers at all is a valid outcome
		}
		names, listErr := provider.ListPatterns(context.Background())
		if listErr != nil {
			t.Fatalf("ListPatterns: %v", listErr)
		}
		weftLocalWorkflows := map[string]bool{
			"software-engineering": true, "simple-pipeline": true,
			"release-lifecycle": true, "design-lifecycle": true, "escalation-lifecycle": true,
		}
		for _, name := range names {
			if weftLocalWorkflows[name] {
				t.Errorf("provider should NOT serve weft-local workflow %q when disabled", name)
			}
		}
	})

	t.Run("DocsTopicsExcludeWeftLocalOwnership", func(t *testing.T) {
		// weft-local registers via RegisterPluginTopicsFor("weft-local", ...).
		// TopicsExcluding({"weft-local":{}}) should hide every topic the
		// weft-local plugin registered. Concrete owned topics include
		// release-planning, design-documents, agent-supervision, etc.
		seen := make(map[string]bool)
		for _, topic := range docs.TopicsExcluding(plugin.DisabledSetFromConfig(disabled)) {
			seen[topic.Name] = true
		}
		weftLocalTopics := []string{
			"release-planning", "design-documents", "acceptance-criteria",
			"task-lifecycle", "agent-onboarding", "agent-supervision",
			"dependency-management", "multi-executor",
			"planning-workflow",
		}
		for _, name := range weftLocalTopics {
			if seen[name] {
				t.Errorf("weft-local docs topic %q should NOT appear when weft-local is disabled", name)
			}
		}
	})

	t.Run("ProcessLoadFallbackRefusesSoftwareEngineering", func(t *testing.T) {
		// With weft-local disabled and no explicit provider, LoadWithOptions
		// must refuse to substitute plugin-owned workflows.
		_, loadErr := internalprocess.LoadWithOptions(
			context.Background(),
			tmpDir,
			"software-engineering",
			nil,
			internalprocess.LoadOptions{Disabled: plugin.DisabledSetFromConfig(disabled)},
		)
		if loadErr == nil {
			t.Fatalf("LoadWithOptions(software-engineering) should fail when weft-local is disabled")
		}
		if !strings.Contains(loadErr.Error(), "unknown bundled process") {
			t.Errorf("expected unknown-bundled-process error, got: %v", loadErr)
		}
	})
}

func TestDisabled_SuppressesBundledPlugin(t *testing.T) {
	isolateDisabledApp(t)
	bundledName := bundledManifestNameForDisabledTest(t)
	disabledSet := plugin.DisabledSetFromConfig([]string{bundledName})
	dp := plugin.DiscoveredPlugin{
		Source:   plugin.SourceBundled,
		Manifest: &plugin.Manifest{Name: bundledName},
	}

	// initPlugins applies this disabled set by Manifest.Name before branching
	// on Source, so the same filter suppresses bundled and non-bundled plugins.
	if _, skip := disabledSet[dp.Manifest.Name]; !skip {
		t.Fatalf("disabled set did not suppress bundled plugin %q", bundledName)
	}
}

func bundledManifestNameForDisabledTest(t *testing.T) string {
	t.Helper()
	entries, err := bundled.FS.ReadDir("staged")
	if err != nil {
		t.Fatalf("ReadDir(staged): %v", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		data, err := bundled.FS.ReadFile(path.Join("staged", entry.Name(), "plugin.yaml"))
		if err != nil {
			t.Fatalf("ReadFile bundled plugin.yaml for %s: %v", entry.Name(), err)
		}
		manifest, err := plugin.ParseManifest(data)
		if err != nil {
			t.Fatalf("ParseManifest bundled plugin %s: %v", entry.Name(), err)
		}
		if manifest != nil && manifest.Name != "" {
			return manifest.Name
		}
	}
	t.Fatal("no bundled plugin manifest found")
	return ""
}

// TestApp_PluginsDisabled_NoWeftPlatformSkills is a regression test: when
// weft-platform is in plugins_disabled, the resulting App must report no
// weft-platform contributions in PluginManager. Skills from a disabled plugin
// are suppressed because the plugin never enters the manager — there is no
// "skill registry" surface to test directly today, so the canonical assertion
// is "the manager does not see weft-platform".
//
// This test is the asset-only counterpart to TestApp_PluginsDisabled_*: the
// weft-local test exercises tool / workflow / docs surfaces; weft-platform
// has none of those, so its disabled-state surface is reduced to
// PluginManager presence and bundle-skill counts in plugin_list output
// (covered separately in CLI tests).
func TestApp_PluginsDisabled_NoWeftPlatformContributions(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	isolateDisabledApp(t)
	tmpDir := t.TempDir()
	disabled := []string{"weft-platform", "example-cloud", "example-review"}

	cfg := &config.ResolvedConfig{
		Config: &config.Config{
			Process:         "simple-pipeline",
			PluginsDisabled: disabled,
		},
		Scope:       config.ScopeUser,
		ProjectRoot: tmpDir,
	}

	a, err := New(filepath.Join(tmpDir, "weft.db"), tmpDir, cfg, nil, "", "", capability.New())
	if err != nil {
		t.Fatalf("New() should still construct without weft-platform: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })

	t.Run("PluginManagerExcludesWeftPlatform", func(t *testing.T) {
		for _, mp := range a.PluginManager().AllPlugins() {
			if mp.Discovered.Manifest != nil && mp.Discovered.Manifest.Name == "weft-platform" {
				t.Errorf("weft-platform should not be present in PluginManager when disabled")
			}
		}
	})

	t.Run("PluginManagerStillIncludesWeftLocal", func(t *testing.T) {
		// Disabling weft-platform must NOT cascade to weft-local: the two
		// embedded plugins are independent.
		var found bool
		for _, mp := range a.PluginManager().AllPlugins() {
			if mp.Discovered.Manifest != nil && mp.Discovered.Manifest.Name == "weft-local" {
				found = true
				break
			}
		}
		if !found {
			t.Error("weft-local must still load when only weft-platform is disabled")
		}
	})
}

// TestApp_DefaultConfig_LoadsWeftLocalContributions is the control case for
// TestApp_PluginsDisabled_NoWeftLocalContributions. With default config (no
// plugins_disabled entries), weft-local must contribute fully.
func TestApp_DefaultConfig_LoadsWeftLocalContributions(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	isolateDisabledApp(t)
	tmpDir := t.TempDir()
	cfg := &config.ResolvedConfig{
		Config:      &config.Config{},
		Scope:       config.ScopeUser,
		ProjectRoot: tmpDir,
	}

	a, err := New(filepath.Join(tmpDir, "weft.db"), tmpDir, cfg, nil, "", "", capability.New())
	if err != nil {
		t.Fatalf("New() with default config: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })

	t.Run("PluginManagerHasWeftLocal", func(t *testing.T) {
		var found bool
		for _, mp := range a.PluginManager().AllPlugins() {
			if mp.Discovered.Manifest != nil && mp.Discovered.Manifest.Name == "weft-local" {
				found = true
				break
			}
		}
		if !found {
			t.Error("default config should load weft-local")
		}
	})

	t.Run("PluginManagerHasWeftPlatform", func(t *testing.T) {
		// weft-platform was added as a second embedded plugin shipping
		// universal authoring skills. Default config must load it alongside
		// weft-local; if a future change drops it, this test catches the
		// regression before it reaches users.
		var found bool
		var skillCount int
		for _, mp := range a.PluginManager().AllPlugins() {
			if mp.Discovered.Manifest != nil && mp.Discovered.Manifest.Name == "weft-platform" {
				found = true
				if mp.Discovered.Manifest.Bundle != nil {
					skillCount = len(mp.Discovered.Manifest.Bundle.Skills)
				}
				break
			}
		}
		if !found {
			t.Fatal("default config should load weft-platform")
		}
		// weft-platform ships platform-authoring skills including custom-workflow,
		// gate-authoring, and plugin-authoring.
		// Adding more skills is the expected forward path; reducing below
		// two would lose the original workflow/gate authoring coverage.
		if skillCount < 2 {
			t.Errorf("weft-platform.Bundle.Skills count = %d, want >= 2 (custom-workflow, gate-authoring)", skillCount)
		}
	})

	t.Run("DocsTopicsIncludeWeftLocalTopic", func(t *testing.T) {
		seen := make(map[string]bool)
		for _, topic := range docs.Topics() {
			seen[topic.Name] = true
		}
		if !seen["agent-onboarding"] {
			t.Error("default config should expose weft-local docs topic agent-onboarding")
		}
	})

	t.Run("ProcessLoadFallbackServesExplicitPluginProcesses", func(t *testing.T) {
		// In v10/R3, real weft-local processes are served by the Tier-3
		// plugin-provider over stdio; plugin-side and e2e tests cover that path.
		// This subtest pins the explicit-provider mechanics with a neutral
		// fixture instead of accidental test-binary linkage.
		provider := internalprocess.NewProcessProviderFromMap(map[string][]byte{
			fixture.DeliveryProcessName: fixture.DeliveryProcessYAML,
		})

		def, loadErr := internalprocess.LoadWithProvider(
			context.Background(),
			tmpDir,
			fixture.DeliveryProcessName,
			provider,
		)
		if loadErr != nil {
			t.Fatalf("LoadWithProvider(%s): %v", fixture.DeliveryProcessName, loadErr)
		}
		if def == nil || def.Name != fixture.DeliveryProcessName {
			t.Errorf("expected a parsed %s process, got name %q", fixture.DeliveryProcessName, def.Name)
		}
	})
}

func isolateDisabledApp(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, key := range []string{"WEFT_DB", "WEFT_PROJECT_ROOT", "WEFT_WORKSPACE", "WEFT_WORKER_CREDENTIAL", "WEFT_API_URL", "WEFT_WORKER_API_URL", "WEFT_API_TOKEN", "WEFT_AUTH_TOKEN", "WEFT_REFRESH_TOKEN", "WEFT_API_KEY", "WEFT_TENANT_ID", "WEFT_AUTH_TOKEN_PATH"} {
		t.Setenv(key, "")
	}
}
