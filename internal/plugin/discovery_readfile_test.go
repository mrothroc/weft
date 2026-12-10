package plugin

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDiskPluginReadFileStaysInPluginDir pins the manifest-path boundary for
// plugins loaded from disk, including materialized bundled plugins. Manifest-named files (docs, schemas, workflows) are
// read relative to the plugin directory; project-local plugins are
// operator-untrusted, so a "../" path must not reach a file outside it. The
// embedded loader already enforces the same rule.
func TestDiskPluginReadFileStaysInPluginDir(t *testing.T) {
	loaders := map[string]func(t *testing.T, parent string) *DiscoveredPlugin{
		"plugin.yaml": func(t *testing.T, parent string) *DiscoveredPlugin {
			writeManifest(t, parent, "p", validManifestYAML)
			dp, err := tryPluginYAML(filepath.Join(parent, "p"), SourceProject, true)
			if err != nil || dp == nil {
				t.Fatalf("tryPluginYAML: %v, %v", dp, err)
			}
			return dp
		},
		"plugin.json": func(t *testing.T, parent string) *DiscoveredPlugin {
			writePluginJSON(t, parent, "p", &PackageManifest{
				Name: "p", Version: "1.0.0", EntryPoint: "bin",
				Components: NewComponentMap(map[string]*Component{"gates": {Enabled: true}}),
			})
			dp, err := tryPluginJSON(filepath.Join(parent, "p"), SourceProject, true)
			if err != nil || dp == nil {
				t.Fatalf("tryPluginJSON: %v, %v", dp, err)
			}
			return dp
		},
		"bundled": func(t *testing.T, parent string) *DiscoveredPlugin {
			versionDir := filepath.Join(parent, "p")
			if err := os.MkdirAll(versionDir, 0o755); err != nil {
				t.Fatal(err)
			}
			dp := bundledDiscoveredPlugin(&Manifest{Name: "p"}, versionDir)
			return &dp
		},
	}
	for name, load := range loaders {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			if err := os.WriteFile(filepath.Join(parent, "secret.txt"), []byte("outside"), 0o600); err != nil {
				t.Fatal(err)
			}
			dp := load(t, parent)
			if err := os.MkdirAll(filepath.Join(dp.Dir, "docs"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dp.Dir, "docs", "in.md"), []byte("inside"), 0o600); err != nil {
				t.Fatal(err)
			}
			if got, err := dp.ReadFile("docs/in.md"); err != nil || string(got) != "inside" {
				t.Fatalf("ReadFile(docs/in.md) = %q, %v; want the in-root file", got, err)
			}
			if err := os.Symlink(filepath.Join(parent, "secret.txt"), filepath.Join(dp.Dir, "docs", "link.md")); err != nil {
				t.Fatal(err)
			}
			for _, escape := range []string{"../secret.txt", "docs/../../secret.txt", "docs/link.md", filepath.Join(parent, "secret.txt"), ".", ""} {
				if got, err := dp.ReadFile(escape); err == nil {
					t.Fatalf("ReadFile(%q) = %q, want a refusal: the path is outside the plugin directory", escape, got)
				}
			}
		})
	}
}
