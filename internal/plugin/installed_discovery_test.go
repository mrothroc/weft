package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// writePluginJSON writes a plugin.json manifest to dir/<name>/plugin.json.
func writePluginJSON(t *testing.T, dir, name string, pm *PackageManifest) {
	t.Helper()
	pluginDir := filepath.Join(dir, name)
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(pm, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	// #nosec G703 -- test helper: pluginDir is rooted at a t.TempDir() and the
	// filename is the constant "plugin.json"; no external/tainted path input.
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writePluginPackageBinary(t *testing.T, dir, name, binaryPath string) {
	t.Helper()
	binPath := filepath.Join(dir, name, filepath.FromSlash(binaryPath))
	if err := os.MkdirAll(filepath.Dir(binPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// #nosec G703 -- test helper: binPath is rooted at a t.TempDir() and built
	// from test-controlled constants (name + runtime.GOOS/GOARCH); not tainted.
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func platformPackageBinaryPath(name string) string {
	return "bin/" + runtime.GOOS + "-" + runtime.GOARCH + "/" + name
}

func packagedCloudDaemonManifest(name string) *PackageManifest {
	platformKey := runtime.GOOS + "/" + runtime.GOARCH
	binaryPath := platformPackageBinaryPath(name)
	return &PackageManifest{
		Name:       name,
		Version:    "1.0.0",
		Transport:  "stdio",
		EntryPoint: "fallback-" + name,
		Platforms: map[string]PlatformEntry{
			platformKey: {BinaryPath: binaryPath},
		},
		Components: NewComponentMap(map[string]*Component{
			"daemon": &Component{
				Enabled: true,
				Capabilities: []CapabilityDecl{
					{Name: "daemon:worker-operator", Category: "worker", Trust: "cloud"},
				},
			},
		}),
	}
}

func TestInstalledPluginDiscovery(t *testing.T) {
	// Isolate HOME so Discover doesn't pick up real user plugins.
	home := t.TempDir()
	t.Setenv("HOME", home)

	userPluginsDir := filepath.Join(home, ".weft", "plugins")

	platformKey := runtime.GOOS + "/" + runtime.GOARCH

	// Create a plugin.json with platform-specific binaries.
	pm := &PackageManifest{
		Name:       "test-installed",
		Version:    "1.0.0",
		EntryPoint: "fallback-binary",
		Platforms: map[string]PlatformEntry{
			platformKey:   {BinaryPath: "bin/" + runtime.GOOS + "-" + runtime.GOARCH + "/test-installed"},
			"linux/s390x": {BinaryPath: "bin/linux-s390x/test-installed"},
		},
		Components: NewComponentMap(map[string]*Component{
			"gates": &Component{Enabled: true},
		}),
	}
	writePluginJSON(t, userPluginsDir, "test-installed", pm)

	// Also create the platform binary directory so we know the path is resolved.
	binDir := filepath.Join(userPluginsDir, "test-installed", "bin", runtime.GOOS+"-"+runtime.GOARCH)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Discover with no project root (only user-global).
	found, err := Discover("")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}

	if len(found) != 1 {
		t.Fatalf("expected 1 plugin, got %d", len(found))
	}

	dp := found[0]

	// Verify plugin was discovered.
	if dp.Manifest.Name != "test-installed" {
		t.Errorf("Name = %q, want %q", dp.Manifest.Name, "test-installed")
	}

	// Verify source is "installed" because it has platforms.
	if dp.Source != SourceInstalled {
		t.Errorf("Source = %q, want %q", dp.Source, SourceInstalled)
	}

	// Verify the correct binary was selected for the current platform.
	expectedBinary := "bin/" + runtime.GOOS + "-" + runtime.GOARCH + "/test-installed"
	if dp.Manifest.Binary != expectedBinary {
		t.Errorf("Binary = %q, want %q", dp.Manifest.Binary, expectedBinary)
	}

	// Verify the PackageJSON is set.
	if dp.PackageJSON == nil {
		t.Fatal("PackageJSON should be non-nil for plugin.json discovery")
	}
	if dp.PackageJSON.Name != "test-installed" {
		t.Errorf("PackageJSON.Name = %q, want %q", dp.PackageJSON.Name, "test-installed")
	}
}

func TestPluginJSONWithPlatformsPreservesProjectSource(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	root := t.TempDir()
	projectPluginsDir := filepath.Join(root, ".weft", "plugins")
	name := "project-packaged"
	pm := packagedCloudDaemonManifest(name)
	writePluginJSON(t, projectPluginsDir, name, pm)
	writePluginPackageBinary(t, projectPluginsDir, name, platformPackageBinaryPath(name))

	found, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("expected 1 plugin, got %d", len(found))
	}
	if found[0].Manifest.Name != name {
		t.Fatalf("Name = %q, want %q", found[0].Manifest.Name, name)
	}
	if found[0].Source != SourceProject {
		t.Fatalf("Source = %q, want %q", found[0].Source, SourceProject)
	}
}

func TestPluginJSONWithPlatformsPreservesUserInstalledSource(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	userPluginsDir := filepath.Join(home, ".weft", "plugins")
	name := "user-packaged"
	pm := packagedCloudDaemonManifest(name)
	writePluginJSON(t, userPluginsDir, name, pm)
	writePluginPackageBinary(t, userPluginsDir, name, platformPackageBinaryPath(name))

	found, err := Discover("")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("expected 1 plugin, got %d", len(found))
	}
	if found[0].Manifest.Name != name {
		t.Fatalf("Name = %q, want %q", found[0].Manifest.Name, name)
	}
	if found[0].Source != SourceInstalled {
		t.Fatalf("Source = %q, want %q", found[0].Source, SourceInstalled)
	}
}

func TestPluginJSONWithPlatformsProjectShadowsUserInstalledWithoutRelabel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	root := t.TempDir()
	name := "shadow-packaged"
	projectPluginsDir := filepath.Join(root, ".weft", "plugins")
	userPluginsDir := filepath.Join(home, ".weft", "plugins")

	projectPM := packagedCloudDaemonManifest(name)
	writePluginJSON(t, projectPluginsDir, name, projectPM)
	writePluginPackageBinary(t, projectPluginsDir, name, platformPackageBinaryPath(name))

	userPM := packagedCloudDaemonManifest(name)
	writePluginJSON(t, userPluginsDir, name, userPM)
	writePluginPackageBinary(t, userPluginsDir, name, platformPackageBinaryPath(name))

	found, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}

	var matches []DiscoveredPlugin
	for _, dp := range found {
		if dp.Manifest != nil && dp.Manifest.Name == name {
			matches = append(matches, dp)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("plugin %q matches = %d, want 1", name, len(matches))
	}
	if matches[0].Source != SourceProject {
		t.Fatalf("shadowing plugin Source = %q, want %q", matches[0].Source, SourceProject)
	}
	wantDir := filepath.Join(projectPluginsDir, name)
	if matches[0].Dir != wantDir {
		t.Fatalf("shadowing plugin Dir = %q, want %q", matches[0].Dir, wantDir)
	}
}

func TestInstalledPluginDiscovery_JSONPrecedenceOverYAML(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	userPluginsDir := filepath.Join(home, ".weft", "plugins")

	// Write both plugin.json and plugin.yaml for the same plugin.
	pm := &PackageManifest{
		Name:       "dual-manifest",
		Version:    "2.0.0",
		EntryPoint: "json-binary",
		Components: NewComponentMap(map[string]*Component{
			"storage": &Component{Enabled: true},
		}),
	}
	writePluginJSON(t, userPluginsDir, "dual-manifest", pm)
	writeManifest(t, userPluginsDir, "dual-manifest", `
name: dual-manifest
version: 1.0.0
transport: stdio
binary: yaml-binary
components:
  gates:
    enabled: true
`)

	found, err := Discover("")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("expected 1 plugin, got %d", len(found))
	}

	dp := found[0]
	// plugin.json should take precedence — version should be 2.0.0 (JSON), not 1.0.0 (YAML).
	if dp.Manifest.Version != "2.0.0" {
		t.Errorf("Version = %q, want %q (plugin.json should take precedence)", dp.Manifest.Version, "2.0.0")
	}
	// Binary should come from JSON entry_point, not YAML binary.
	if dp.Manifest.Binary != "json-binary" {
		t.Errorf("Binary = %q, want %q", dp.Manifest.Binary, "json-binary")
	}
}

func TestInstalledPluginDiscovery_FallbackToEntryPoint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	userPluginsDir := filepath.Join(home, ".weft", "plugins")

	// Plugin with platforms that do NOT include the current platform.
	pm := &PackageManifest{
		Name:       "no-match-plat",
		Version:    "1.0.0",
		EntryPoint: "universal-binary",
		Platforms: map[string]PlatformEntry{
			"plan9/amd64": {BinaryPath: "bin/plan9-amd64/plugin"},
		},
		Components: NewComponentMap(map[string]*Component{
			"gates": &Component{Enabled: true},
		}),
	}
	writePluginJSON(t, userPluginsDir, "no-match-plat", pm)

	found, err := Discover("")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("expected 1 plugin, got %d", len(found))
	}

	// Should fall back to entry_point since current platform is not in the map.
	if found[0].Manifest.Binary != "universal-binary" {
		t.Errorf("Binary = %q, want %q (should fall back to entry_point)", found[0].Manifest.Binary, "universal-binary")
	}
}

func TestInstalledPluginDiscovery_BackwardCompatYAMLOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	root := t.TempDir()
	pluginsDir := filepath.Join(root, ".weft", "plugins")

	// Only write plugin.yaml (no plugin.json).
	writeManifest(t, pluginsDir, "yaml-only", `
name: yaml-only
version: 1.0.0
transport: stdio
binary: yaml-bin
components:
  gates:
    enabled: true
`)

	found, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("expected 1 plugin, got %d", len(found))
	}
	if found[0].Manifest.Name != "yaml-only" {
		t.Errorf("Name = %q, want %q", found[0].Manifest.Name, "yaml-only")
	}
	if found[0].Source != SourceProject {
		t.Errorf("Source = %q, want %q", found[0].Source, SourceProject)
	}
	// PackageJSON should be nil for YAML-only plugins.
	if found[0].PackageJSON != nil {
		t.Error("PackageJSON should be nil for YAML-only plugins")
	}
}

func TestInstalledPluginDiscovery_ManagerLoads(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	userPluginsDir := filepath.Join(home, ".weft", "plugins")

	pm := &PackageManifest{
		Name:       "loadable-plugin",
		Version:    "1.0.0",
		EntryPoint: "some-binary",
		Components: NewComponentMap(map[string]*Component{
			"gates": &Component{Enabled: true},
		}),
	}
	writePluginJSON(t, userPluginsDir, "loadable-plugin", pm)

	found, err := Discover("")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("expected 1 plugin, got %d", len(found))
	}

	// Load into the manager — this should not panic or error on the manifest
	// structure. The binary won't resolve (it doesn't exist), but the plugin
	// should still be tracked in a failed state.
	mgr := NewPluginManager()
	err = mgr.Load(found)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	mp, ok := mgr.GetPlugin("loadable-plugin")
	if !ok {
		t.Fatal("plugin not found in manager after Load")
	}
	// The binary doesn't actually exist on disk, so it should be in a failed state
	// due to binary resolution failure. That's expected and confirms the pipeline works.
	if mp.State != StateFailed {
		// If it somehow resolved (e.g., a binary named "some-binary" exists on PATH),
		// that's also fine.
		if mp.State != StateLoaded {
			t.Errorf("State = %q, want %q or %q", mp.State, StateFailed, StateLoaded)
		}
	}
}
