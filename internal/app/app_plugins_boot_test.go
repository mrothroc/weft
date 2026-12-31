package app

import (
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func TestBootStdioPlugins_SkipsAssetOnlyPlugin(t *testing.T) {
	binary := testExecutablePath(t, "true")

	pm := plugin.NewPluginManager()
	discovered := []plugin.DiscoveredPlugin{
		{
			Manifest: &plugin.Manifest{
				Name:      "asset-only-plugin",
				Version:   "1.0.0",
				Transport: "stdio",
				Binary:    binary,
				Bundle: &plugin.Bundle{
					Skills: []plugin.BundleSkill{
						{ID: "boot-skill", Path: "skills/boot.md"},
					},
				},
			},
			Dir:    t.TempDir(),
			Source: plugin.SourceUser,
		},
		{
			Manifest: &plugin.Manifest{
				Name:      "runtime-plugin",
				Version:   "1.0.0",
				Transport: "stdio",
				Binary:    binary,
				Components: plugin.NewComponentMap(map[string]*plugin.Component{
					// Declare activate_when so the component is a legitimate,
					// owned runtime component under precedence-only Reconcile.
					// (Enabled-but-silent components are an anti-pattern guarded
					// by TestEmbeddedPluginManifestsDeclareActivateWhen and are
					// invisible to ownership-based boot by design.)
					"meta": &plugin.Component{
						Enabled:      true,
						ActivateWhen: map[string]interface{}{"mode": "*"},
					},
				}),
			},
			Dir:    t.TempDir(),
			Source: plugin.SourceUser,
		},
	}
	if err := pm.Load(discovered); err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	assetOnly, ok := pm.GetPlugin("asset-only-plugin")
	if !ok {
		t.Fatal("asset-only-plugin was not loaded")
	}
	if assetOnly.State != plugin.StateLoaded {
		t.Fatalf("asset-only-plugin initial state = %s, want %s", assetOnly.State, plugin.StateLoaded)
	}
	runtime, ok := pm.GetPlugin("runtime-plugin")
	if !ok {
		t.Fatal("runtime-plugin was not loaded")
	}
	if runtime.State != plugin.StateLoaded {
		t.Fatalf("runtime-plugin initial state = %s, want %s", runtime.State, plugin.StateLoaded)
	}

	snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)
	heartbeats, err := bootStdioPlugins(pm, snap)
	if err != nil {
		t.Fatal(err)
	}
	defer stopHeartbeats(heartbeats)

	assetOnly, _ = pm.GetPlugin("asset-only-plugin")
	if assetOnly.State != plugin.StateLoaded {
		t.Fatalf("asset-only-plugin state = %s, want %s", assetOnly.State, plugin.StateLoaded)
	}
	runtime, _ = pm.GetPlugin("runtime-plugin")
	if runtime.State == plugin.StateLoaded {
		t.Fatalf("runtime-plugin state = %s, want activation attempt to leave loaded state", runtime.State)
	}
}

// TestBootStdioPlugins_SkipsZeroOwnershipPlugin is the boot-logic regression
// guard for the zero-ownership-skip behavior.
//
// Under precedence-only Reconcile, a plugin that owns ZERO components after
// Reconcile must NOT be spawned by the boot path — otherwise a superseded
// stdio plugin boots and eagerly opens/migrates .weft/sdlc.db during handshake
// (the plugin_eof / "no such table: task_queue" crash class).
//
// The first subtest gets this zero-owned shape from the illustrative fixture:
// its hypothetical higher-precedence storage/review plugin declares a superset
// of weft-local's components, including gates and the Git protocol.
// TestBootStdioPlugins_RetainedComponentSet separately covers providers
// that declare a subset, leaving weft-local with its own runtime bindings.
//
// The contract this pins:
//
//   - With a higher-precedence superset, weft-local owns
//     NOTHING and is not activated (zero-ownership skip).
//   - With NO higher-precedence provider present, weft-local IS activated for
//     all its declared components by precedence.
func TestBootStdioPlugins_SkipsZeroOwnershipPlugin(t *testing.T) {
	local, cloud := loadCompositionManifests(t)
	// Both fixture manifests use stdio. Force the field so the boot path's
	// stdio filter exercises them even when a fixture omits it.
	local.Transport = "stdio"
	cloud.Transport = "stdio"

	t.Run("higher-precedence-superset-weft-local-owns-nothing", func(t *testing.T) {
		cloud.Components.Set(daemonproto.ComponentGitHost, &plugin.Component{Enabled: true, ProtocolOnly: true})
		pm := plugin.NewPluginManager()
		pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
			Manifest: local,
			Source:   plugin.SourceEmbedded,
		}, stubTransport{})
		pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
			Manifest: cloud,
			Source:   plugin.SourceUser,
		}, stubTransport{})

		snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)
		heartbeats, err := bootStdioPlugins(pm, snap)
		if err != nil {
			t.Fatal(err)
		}
		defer stopHeartbeats(heartbeats)

		// The higher-precedence fixture wins every weft-local component and leaves the
		// bundled plugin owning nothing; the boot path must skip it.
		active := pm.ActiveComponentsFor("weft-local")
		if len(active) != 0 {
			t.Fatalf("weft-local should own no components under a higher-precedence superset; got active components %v", active)
		}
		if active := pm.ActiveComponentsFor("example-cloud"); len(active) == 0 {
			t.Fatalf("example-cloud should own and activate its components by precedence; got none active")
		}
	})

	t.Run("no-higher-provider-weft-local-activated", func(t *testing.T) {
		pm := plugin.NewPluginManager()
		pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
			Manifest: local,
			Source:   plugin.SourceEmbedded,
		}, stubTransport{})

		snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)
		heartbeats, err := bootStdioPlugins(pm, snap)
		if err != nil {
			t.Fatal(err)
		}
		defer stopHeartbeats(heartbeats)

		// With no higher-precedence provider, weft-local owns every enabled
		// component it declares and MUST be activated for that retained set.
		if active := pm.ActiveComponentsFor("weft-local"); len(active) == 0 {
			t.Fatalf("weft-local should be activated when it is the sole provider; got none active")
		}
	})
}

func stopHeartbeats(heartbeats map[string]*plugin.HeartbeatDispatcher) {
	for _, hb := range heartbeats {
		if hb != nil {
			hb.Stop()
		}
	}
}

func testExecutablePath(t *testing.T, name string) string {
	t.Helper()

	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("LookPath(%q): %v", name, err)
	}
	if filepath.IsAbs(path) {
		return path
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("Abs(%q): %v", path, err)
	}
	return abs
}

func TestInitPlugins_ReviewOwnerDeclaresNoGateTypes(t *testing.T) {
	for _, typed := range []bool{false, true} {
		t.Run(fmt.Sprintf("typed=%v", typed), func(t *testing.T) {
			root := writeBootReviewOwner(t, typed)
			pr := initPlugins(t.Context(), filepath.Join(root, "weft.db"), root, bootStdioTestConfig(), "", capability.New(), nil)
			cleanupPluginResult(t, pr)
			if owner, _ := pr.pluginMgr.OwnerForComponent("review"); owner != "aaa-review-empty" {
				t.Fatalf("fixture review owner=%q, want aaa-review-empty", owner)
			}
			assertBootReviewDiagnostic(t, pr.bootErr, typed)
		})
	}
}

func TestNew_ReviewOwnerDeclaresNoGateTypes(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	for _, typed := range []bool{false, true} {
		t.Run(fmt.Sprintf("typed=%v", typed), func(t *testing.T) {
			root := writeBootReviewOwner(t, typed)
			a, err := New(filepath.Join(root, "weft.db"), root, &config.ResolvedConfig{Config: &config.Config{}}, nil, "", "", capability.New())
			if a != nil {
				t.Cleanup(func() { _ = a.Close() })
			}
			assertBootReviewDiagnostic(t, err, typed)
		})
	}
}

func writeBootReviewOwner(t *testing.T, typed bool) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root := t.TempDir()
	dir := filepath.Join(root, ".weft", "plugins", "aaa-review-empty")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	c := &plugin.Component{Enabled: true}
	if typed {
		c.HandlesGateTypes = []string{"fixture_check"}
	}
	m := &plugin.Manifest{Name: "aaa-review-empty", Version: "1.0.0", Transport: "http", Endpoint: "http://127.0.0.1:1", Components: plugin.NewComponentMap(map[string]*plugin.Component{"review": c})}
	data, err := yaml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return root
}

func assertBootReviewDiagnostic(t *testing.T, err error, typed bool) {
	t.Helper()
	if typed {
		if err != nil {
			t.Fatalf("typed owner boot failed: %v", err)
		}
		return
	}
	if err == nil {
		t.Fatal("boot succeeded with an owner that advertises nothing")
	}
	var diagnostic *plugin.ReviewOwnerDeclaresNoGateTypesError
	if !errors.As(err, &diagnostic) || diagnostic.Plugin != "aaa-review-empty" || !strings.Contains(err.Error(), "handles_gate_types") {
		t.Fatalf("missing typed owner diagnostic: %v", err)
	}
}
