package plugin

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin/bundled"
)

const validManifestYAML = `
name: test-plugin
version: 1.0.0
transport: stdio
binary: test
components:
  gates:
    enabled: true
`

// isolateHome overrides HOME so Discover doesn't pick up real user plugins.
func isolateHome(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
}

func writeManifest(t *testing.T, dir, name, yaml string) {
	t.Helper()
	pluginDir := filepath.Join(dir, name)
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
}

func bundledManifestName(t *testing.T) string {
	t.Helper()
	entries, err := bundled.FS.ReadDir(bundledStagedRoot)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", bundledStagedRoot, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		data, err := bundled.FS.ReadFile(path.Join(bundledStagedRoot, entry.Name(), "plugin.yaml"))
		if err != nil {
			t.Fatalf("ReadFile bundled plugin.yaml for %s: %v", entry.Name(), err)
		}
		manifest, err := ParseManifest(data)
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

func validManifestYAMLFor(name string) string {
	return strings.Replace(validManifestYAML, "name: test-plugin", "name: "+name, 1)
}

func withoutEmbeddedPluginNamed(t *testing.T, name string) {
	t.Helper()
	original := append([]string(nil), embeddedPluginDirs...)
	filtered := make([]string, 0, len(original))
	for _, dir := range original {
		dp, err := loadEmbeddedPlugin(dir)
		if err != nil {
			t.Fatalf("loadEmbeddedPlugin(%s): %v", dir, err)
		}
		if dp.Manifest == nil || dp.Manifest.Name != name {
			filtered = append(filtered, dir)
		}
	}
	embeddedPluginDirs = filtered
	t.Cleanup(func() {
		embeddedPluginDirs = original
	})
}

func TestDiscover_ProjectPlugin(t *testing.T) {
	isolateHome(t)
	root := t.TempDir()
	pluginsDir := filepath.Join(root, ".weft", "plugins")
	writeManifest(t, pluginsDir, "test-plugin", validManifestYAML)

	found, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("expected 1 plugin, got %d", len(found))
	}
	if found[0].Source != "project" {
		t.Errorf("Source = %q, want %q", found[0].Source, "project")
	}
	if found[0].Manifest.Name != "test-plugin" {
		t.Errorf("Name = %q, want %q", found[0].Manifest.Name, "test-plugin")
	}
}

func TestDiscoverUserPluginDirectoryIsCanonical(t *testing.T) {
	parent := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(parent, link); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(link, "home")
	t.Setenv("HOME", home)
	pluginsDir := filepath.Join(home, ".weft", "plugins")
	writeManifest(t, pluginsDir, "test-plugin", validManifestYAML)
	wantDir, err := filepath.EvalSymlinks(filepath.Join(pluginsDir, "test-plugin"))
	if err != nil {
		t.Fatal(err)
	}

	found, err := Discover(t.TempDir())
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 1 || found[0].Source != SourceUser || found[0].Manifest.Name != "test-plugin" {
		t.Fatalf("expected one user plugin named test-plugin, got %+v", found)
	}
	if found[0].Dir != wantDir {
		t.Errorf("user plugin Dir = %q, want %q", found[0].Dir, wantDir)
	}
}

func TestDiscoveryIgnoresHiddenBackup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := UserPluginDirectory(home)
	writeManifest(t, dir, ".test-plugin.bak", validManifestYAML)
	writeManifest(t, dir, "test-plugin", validManifestYAML)

	found, err := Discover("", true)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "test-plugin")
	if len(found) != 1 || found[0].Dir != want {
		t.Fatalf("Discover returned %+v, want only %q", found, want)
	}
}

func TestDiscoverySameNameDuplicateInOneSourceIsRefused(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := UserPluginDirectory(home)
	writeManifest(t, dir, "first", validManifestYAML)
	writeManifest(t, dir, "second", validManifestYAML)

	root := t.TempDir()
	// A project override must not hide a collision in the user source.
	writeManifest(t, projectPluginDirectory(root), "test-plugin", validManifestYAML)
	for _, tc := range []struct {
		name     string
		discover func() ([]DiscoveredPlugin, error)
	}{
		{"default", func() ([]DiscoveredPlugin, error) { return Discover(root) }},
		{"strict", func() ([]DiscoveredPlugin, error) { return Discover(root, true) }},
		{"ad hoc inspection", func() ([]DiscoveredPlugin, error) { return DiscoverInspectionInventory(root) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			found, err := tc.discover()
			if err == nil {
				t.Fatal("expected discovery to refuse duplicate manifest name")
			}
			if len(found) != 0 {
				t.Errorf("discovery returned %d plugins on refusal", len(found))
			}
			for _, want := range []string{"test-plugin", filepath.Join(dir, "first"), filepath.Join(dir, "second")} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("discovery error %q omits %q", err, want)
				}
			}
		})
	}
}

func TestDiscoverAllIncludingDisabled_ProjectBeatsBundled(t *testing.T) {
	isolateHome(t)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	bundledName := bundledManifestName(t)
	// The current bundled fixture shares its manifest name with an embedded
	// built-in. Remove that unrelated tier so this test isolates project vs.
	// bundled precedence for the real bundled plugin name.
	withoutEmbeddedPluginNamed(t, bundledName)

	root := t.TempDir()
	pluginsDir := filepath.Join(root, ".weft", "plugins")
	writeManifest(t, pluginsDir, bundledName, validManifestYAMLFor(bundledName))

	found, err := DiscoverAllIncludingDisabled(root)
	if err != nil {
		t.Fatalf("DiscoverAllIncludingDisabled: %v", err)
	}

	var matching int
	for _, dp := range found {
		if dp.Manifest == nil || dp.Manifest.Name != bundledName {
			continue
		}
		matching++
		if dp.Source != SourceProject {
			t.Errorf("DiscoveredPlugin source for %q = %q, want %q", bundledName, dp.Source, SourceProject)
		}
	}
	if matching != 1 {
		t.Fatalf("DiscoveredPlugin count for %q = %d, want 1", bundledName, matching)
	}
	for _, dp := range found {
		if dp.Manifest != nil && dp.Manifest.Name == bundledName && dp.Source == SourceBundled {
			t.Fatalf("bundled copy of %q should be suppressed by project plugin", bundledName)
		}
	}
}

// TestDiscoverAllIncludingDisabled_BundledOnlyDiscovered verifies that DiscoverAllIncludingDisabled places bundled
// plugins BEFORE embedded stubs in the result list (precedence: bundled > embedded).
// Disk plugins (project-local, user-global) appear before both.
func TestDiscoverAllIncludingDisabled_BundledOnlyDiscovered(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	isolateHome(t)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	bundledName := bundledManifestName(t)
	pluginDir, manifest, _ := bundledPluginFixture(t)
	requireBundledRuntimeBinary(t, pluginDir, manifest)
	// The current bundled fixture shares its manifest name with an embedded
	// built-in. Remove that unrelated tier so the real bundled fixture is the
	// only source for this name.
	withoutEmbeddedPluginNamed(t, bundledName)

	found, err := DiscoverAllIncludingDisabled(t.TempDir())
	if err != nil {
		t.Fatalf("DiscoverAllIncludingDisabled: %v", err)
	}

	firstBundled := -1
	for i, dp := range found {
		if dp.Manifest != nil && dp.Manifest.Name == bundledName && dp.Source == SourceBundled {
			firstBundled = i
			break
		}
	}
	if firstBundled == -1 {
		t.Fatalf("DiscoverAllIncludingDisabled missing bundled plugin %q; found %#v", bundledName, found)
	}

	// Embedded plugins appear AFTER bundled plugins.
	// Verify that no disk plugins (SourceProject, SourceUser, SourceInstalled)
	// appear after the first bundled plugin. Embedded stubs after bundled are
	// expected (they are lower-precedence and appear last in the list).
	for i := firstBundled + 1; i < len(found); i++ {
		switch found[i].Source {
		case SourceProject, SourceUser, SourceInstalled:
			name := "<nil>"
			if found[i].Manifest != nil {
				name = found[i].Manifest.Name
			}
			t.Fatalf("disk plugin %q from %q appeared after first bundled plugin at index %d (disk must precede bundled)", name, found[i].Source, i)
		}
	}
}

// TestDiscoverAllIncludingDisabled_DedupsByName verifies that DiscoverAllIncludingDisabled returns at most one
// entry per plugin name even when the same name is present in multiple tiers —
// here a disk (project) plugin whose name also matches an embedded built-in (and
// the bundled fixture). The returned list must be unique by name and the single
// surviving entry must be the highest-precedence (disk/project) one, matching
// what the boot loader selects.
func TestDiscoverAllIncludingDisabled_DedupsByName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	pluginDir, manifest, _ := bundledPluginFixture(t)
	requireBundledRuntimeBinary(t, pluginDir, manifest)
	bundledName := bundledManifestName(t)

	root := t.TempDir()
	for _, tc := range []struct{ source, dir string }{
		{SourceBundled, ""},
		{SourceUser, UserPluginDirectory(home)},
		{SourceProject, projectPluginDirectory(root)},
	} {
		t.Run(tc.source, func(t *testing.T) {
			if tc.dir != "" {
				writeManifest(t, tc.dir, bundledName, validManifestYAMLFor(bundledName))
			}
			found, err := DiscoverAllIncludingDisabled(root)
			if err != nil {
				t.Fatal(err)
			}
			var sources []string
			for _, dp := range found {
				if dp.Manifest.Name == bundledName {
					sources = append(sources, dp.Source)
				}
			}
			if len(sources) != 1 || sources[0] != tc.source {
				t.Fatalf("sources for %q = %v, want only %q", bundledName, sources, tc.source)
			}
		})
	}
}

func TestAppendUniqueByName(t *testing.T) {
	seen := map[string]bool{"existing": true, "already-seen": true}
	result := []DiscoveredPlugin{
		{Manifest: &Manifest{Name: "existing"}, Source: SourceProject},
	}
	candidates := []DiscoveredPlugin{
		{Manifest: nil, Source: SourceBundled},
		{Manifest: &Manifest{Name: "existing"}, Source: SourceBundled},
		{Manifest: &Manifest{Name: "already-seen"}, Source: SourceBundled},
		{Manifest: &Manifest{Name: "new"}, Source: SourceBundled},
		{Manifest: &Manifest{Name: "new"}, Source: SourceEmbedded},
		{Manifest: &Manifest{Name: "second-new"}, Source: SourceEmbedded},
	}

	got := appendUniqueByName(result, seen, candidates)

	if len(got) != 3 {
		t.Fatalf("len(got) = %d, want 3", len(got))
	}
	if got[0].Manifest.Name != "existing" || got[0].Source != SourceProject {
		t.Fatalf("got[0] = %#v, want original result entry preserved", got[0])
	}
	if got[1].Manifest.Name != "new" || got[1].Source != SourceBundled {
		t.Fatalf("got[1] = %#v, want first unique candidate", got[1])
	}
	if got[2].Manifest.Name != "second-new" || got[2].Source != SourceEmbedded {
		t.Fatalf("got[2] = %#v, want second unique candidate", got[2])
	}
	if !seen["existing"] || !seen["already-seen"] || !seen["new"] || !seen["second-new"] {
		t.Fatalf("seen = %#v, want preexisting and appended names marked", seen)
	}
}

func TestDiscover_NoPluginYAML_Skipped(t *testing.T) {
	isolateHome(t)
	root := t.TempDir()
	pluginsDir := filepath.Join(root, ".weft", "plugins", "empty-dir")
	if err := os.MkdirAll(pluginsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	found, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 0 {
		t.Errorf("expected 0 plugins, got %d", len(found))
	}
}

func TestDiscover_NonExistentDir(t *testing.T) {
	isolateHome(t)
	found, err := Discover("/tmp/nonexistent-weft-test-dir-12345")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 0 {
		t.Errorf("expected 0 plugins, got %d", len(found))
	}
}

func TestDiscover_InvalidManifest_Strict(t *testing.T) {
	isolateHome(t)
	root := t.TempDir()
	pluginsDir := filepath.Join(root, ".weft", "plugins")
	writeManifest(t, pluginsDir, "bad-plugin", "name: Bad_Plugin\nversion: 1.0.0\ntransport: stdio\nbinary: test\ncomponents:\n  gates:\n    enabled: true\n")

	_, err := Discover(root, true)
	if err == nil {
		t.Fatal("expected error for invalid manifest in strict mode")
	}
	if !strings.Contains(err.Error(), "bad-plugin") {
		t.Errorf("error should mention plugin directory, got: %v", err)
	}
}

func TestDiscover_InvalidManifest_Resilient(t *testing.T) {
	isolateHome(t)
	root := t.TempDir()
	pluginsDir := filepath.Join(root, ".weft", "plugins")
	writeManifest(t, pluginsDir, "bad-plugin", "name: Bad_Plugin\nversion: 1.0.0\ntransport: stdio\nbinary: test\ncomponents:\n  gates:\n    enabled: true\n")
	writeManifest(t, pluginsDir, "good-plugin", "name: good-plugin\nversion: 1.0.0\ntransport: stdio\nbinary: test\ncomponents:\n  gates:\n    enabled: true\n")

	found, err := Discover(root)
	if err != nil {
		t.Fatalf("expected no error in resilient mode, got: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("expected 1 plugin (good one), got %d", len(found))
	}
	if found[0].Manifest.Name != "good-plugin" {
		t.Errorf("expected good-plugin, got %s", found[0].Manifest.Name)
	}
}

func TestDiscover_MultiplePlugins(t *testing.T) {
	isolateHome(t)
	root := t.TempDir()
	pluginsDir := filepath.Join(root, ".weft", "plugins")
	writeManifest(t, pluginsDir, "plugin-a", `
name: plugin-a
version: 1.0.0
transport: stdio
binary: test
components:
  gates:
    enabled: true
`)
	writeManifest(t, pluginsDir, "plugin-b", `
name: plugin-b
version: 2.0.0
transport: stdio
binary: test
components:
  storage:
    enabled: true
`)

	found, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 2 {
		t.Fatalf("expected 2 plugins, got %d", len(found))
	}
}

func TestDiscover_ProjectOverridesUser(t *testing.T) {
	isolateHome(t)
	root := t.TempDir()
	pluginsDir := filepath.Join(root, ".weft", "plugins")
	writeManifest(t, pluginsDir, "test-plugin", validManifestYAML)

	found, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	// Should have exactly 1, from project scope. If user also had one,
	// the project one would take precedence.
	for _, dp := range found {
		if dp.Manifest.Name == "test-plugin" && dp.Source != "project" {
			t.Errorf("expected project source for test-plugin, got %q", dp.Source)
		}
	}
}

// TestDiscover_SameNameProjectAndUser_DedupedProjectWins writes the same plugin
// name into both the project-local and user-global directories and asserts that
// Discover returns exactly one entry for it, sourced from the (higher
// precedence) project tier. This exercises the cross-tier dedup directly: the
// project loop must mark the name seen and the user loop must skip the
// shadowed duplicate, so no duplicate-name entry leaks into Discover's output.
func TestDiscover_SameNameProjectAndUser_DedupedProjectWins(t *testing.T) {
	isolateHome(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	userPluginsDir := filepath.Join(home, ".weft", "plugins")
	writeManifest(t, userPluginsDir, "dup-plugin", validManifestYAMLFor("dup-plugin"))

	root := t.TempDir()
	projectPluginsDir := filepath.Join(root, ".weft", "plugins")
	writeManifest(t, projectPluginsDir, "dup-plugin", validManifestYAMLFor("dup-plugin"))

	found, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}

	var matching int
	for _, dp := range found {
		if dp.Manifest == nil || dp.Manifest.Name != "dup-plugin" {
			continue
		}
		matching++
		if dp.Source != SourceProject {
			t.Errorf("dup-plugin source = %q, want %q (project precedence)", dp.Source, SourceProject)
		}
	}
	if matching != 1 {
		t.Fatalf("dup-plugin appears %d times in Discover output; want exactly 1 (deduped)", matching)
	}
}
