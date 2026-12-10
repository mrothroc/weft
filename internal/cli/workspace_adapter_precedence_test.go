package cli

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/bundledprereq"
)

// TestResolveWorkspacePlugins_ReconcilePopulatesStorageOwnership proves that
// the workspace CLI plugin-resolution path runs PluginManager.Reconcile, which
// publishes the authoritative ownership map by source precedence
// (project > user/installed > embedded > bundled). Before the release-8841
// precedence cleanup this path did Discover -> Load -> ActivateFromConfig ->
// PreferredPluginForComponent and never called Reconcile, so pm.ownership
// stayed empty and the ComponentRouter fell back to its legacy source-rank scan.
//
// The test injects two real storage providers via the workspaceDiscover hook —
// a higher-precedence user-installed copy of the staged bundled weft-local and
// a bundled-rank copy — and asserts the user-rank provider both wins ownership
// AND is recorded in the authoritative map (an empty map would mean Reconcile
// never ran).
func TestResolveWorkspacePlugins_ReconcilePopulatesStorageOwnership(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", "")
	userProvider, bundledProvider := stagedStorageProviderPair(t)
	root := t.TempDir()
	initializeStoreLoaderRoot(t, root)
	binary := userProvider.Manifest.Binary
	if !filepath.IsAbs(binary) {
		binary = filepath.Join(userProvider.Dir, binary)
	}
	userProvider.Dir = filepath.Join(home, ".weft", "plugins", userProvider.Manifest.Name)
	userProvider.Manifest.Binary = binary
	if err := os.MkdirAll(userProvider.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := "name: " + userProvider.Manifest.Name + "\nversion: 0.1.0\ntransport: stdio\nbinary: " + binary + "\nconsumes_local_store: true\ncomponents:\n  storage:\n    enabled: true\n"
	if err := os.WriteFile(filepath.Join(userProvider.Dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}

	origDiscover := workspaceDiscover
	workspaceDiscover = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		return []plugin.DiscoveredPlugin{userProvider, bundledProvider}, nil
	}
	t.Cleanup(func() { workspaceDiscover = origDiscover })

	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })

	if err := resolveWorkspacePlugins(pm, root, "", &config.Config{}, true); err != nil {
		t.Fatalf("resolveWorkspacePlugins: %v", err)
	}

	owner, ok := pm.OwnerForComponent("storage")
	if !ok {
		t.Fatal("OwnerForComponent(storage) not recorded — resolveWorkspacePlugins did not populate the authoritative ownership map via Reconcile")
	}
	if owner != userProvider.Manifest.Name {
		t.Fatalf("OwnerForComponent(storage) = %q, want higher-precedence user provider %q", owner, userProvider.Manifest.Name)
	}

	// The selected storage provider (the same call newWorkspaceAdapter makes)
	// must be the higher-precedence user-rank provider, agreeing with the
	// authoritative ownership map.
	mp, found := pm.PreferredPluginForComponent("storage")
	if !found {
		t.Fatal("PreferredPluginForComponent(storage) found no active provider")
	}
	if mp.Discovered.Manifest.Name != userProvider.Manifest.Name {
		t.Fatalf("selected storage provider = %q, want user-rank %q", mp.Discovered.Manifest.Name, userProvider.Manifest.Name)
	}
}

func TestResolveWorkspacePlugins_AttachesPluginConfigBeforeLoad(t *testing.T) {
	userAPIURL := "https://user-auth.example.com"
	manifestAPIURL := "https://manifest-auth.example.com"

	home := t.TempDir()
	t.Setenv("HOME", home)
	unsetEnvForTest(t, "WEFT_API_URL")
	userConfigDir := filepath.Join(home, ".weft")
	if err := os.MkdirAll(userConfigDir, 0o755); err != nil {
		t.Fatalf("MkdirAll user config dir: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(userConfigDir, "config.json"),
		[]byte(`{"auth.api_url":"`+userAPIURL+`"}`),
		0o644,
	); err != nil {
		t.Fatalf("write user config: %v", err)
	}

	discoveredPlugin := plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name:      "example-cloud",
			Version:   "1.0.0",
			Transport: "stdio",
			Binary:    "definitely-missing-weft-test-binary",
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"auth": {
					Enabled: false,
					Config: map[string]interface{}{
						"api_url": manifestAPIURL,
					},
				},
			}),
		},
		Dir:    t.TempDir(),
		Source: plugin.SourceUser,
	}

	origDiscover := workspaceDiscover
	workspaceDiscover = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		return []plugin.DiscoveredPlugin{discoveredPlugin}, nil
	}
	t.Cleanup(func() { workspaceDiscover = origDiscover })

	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })

	if err := resolveWorkspacePlugins(pm, t.TempDir(), "", &config.Config{PluginsDisabled: []string{"weft-local"}}, true); err != nil {
		t.Fatalf("resolveWorkspacePlugins: %v", err)
	}

	mp, ok := pm.GetPlugin("example-cloud")
	if !ok {
		t.Fatal("example-cloud was not loaded")
	}
	configJSON := mp.Discovered.Env["WEFT_PLUGIN_CONFIG"]
	if configJSON == "" {
		t.Fatal("WEFT_PLUGIN_CONFIG was not attached before plugin load")
	}

	var snapshot coreplugin.ConfigSnapshot
	if err := json.Unmarshal([]byte(configJSON), &snapshot); err != nil {
		t.Fatalf("unmarshal WEFT_PLUGIN_CONFIG: %v", err)
	}
	if got := snapshot.String("auth.api_url"); got != userAPIURL {
		t.Fatalf("snapshot auth.api_url = %q, want user config value %q, not manifest default %q", got, userAPIURL, manifestAPIURL)
	}
}

func unsetEnvForTest(t *testing.T, key string) {
	t.Helper()
	value, ok := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("Unsetenv(%s): %v", key, err)
	}
	t.Cleanup(func() {
		if ok {
			_ = os.Setenv(key, value)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

// stagedStorageProviderPair returns two DiscoveredPlugins backed by the real
// staged bundled weft-local binary (which serves the "storage" component): one
// re-tagged as a user-installed disk plugin (higher precedence) and one as the
// bundled default (lower precedence). They carry distinct names so Reconcile can
// pick a single winner by source rank.
func stagedStorageProviderPair(t *testing.T) (user, bundled plugin.DiscoveredPlugin) {
	t.Helper()
	staged, err := plugin.MaterializeBundled(slog.Default())
	if err != nil {
		t.Fatalf("MaterializeBundled: %v", err)
	}
	var base *plugin.DiscoveredPlugin
	for i := range staged {
		if staged[i].Manifest == nil {
			continue
		}
		for _, comp := range staged[i].Manifest.EnabledComponents() {
			if comp == "storage" {
				base = &staged[i]
				break
			}
		}
		if base != nil {
			break
		}
	}
	if base == nil {
		bundledprereq.FailMissingArtifact(t, bundledprereq.RuntimeBinaryRelativePath)
	}

	user = *base
	user.Source = plugin.SourceUser
	userManifest := *base.Manifest
	userManifest.Name = base.Manifest.Name + "-user"
	user.Manifest = &userManifest

	bundled = *base
	bundled.Source = plugin.SourceBundled
	return user, bundled
}
