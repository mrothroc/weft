package plugin

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/bundledcache"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestBundledCache_SeparatesLegacyGeneration(t *testing.T) {
	for _, mode := range []string{"home", "runtime", "explicit"} {
		t.Run(mode, func(t *testing.T) {
			var legacy string
			switch mode {
			case "home":
				legacy = filepath.Join(allowBundledHomeResolution(t), ".weft", "cache", "bundled-plugins")
			case "runtime":
				_, layout := runtimeCacheFixture(t)
				if err := runtimepath.EnsureRoot(layout); err != nil {
					t.Fatal(err)
				}
				legacy = filepath.Join(layout.Root, "cache", "bundled-plugins")
			case "explicit":
				t.Setenv("WEFT_RUNTIME_DIR", "")
				legacy = filepath.Join(t.TempDir(), "cache")
				t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", legacy)
			}
			legacyLock := filepath.Join(legacy, "weft-local.lock")
			legacyPayload := filepath.Join(legacy, "removed-plugin")
			for _, path := range []string{legacyLock, legacyPayload} {
				if err := os.MkdirAll(path, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "sentinel"), []byte("legacy"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			root, err := BundledCacheRoot()
			if err != nil || root != bundledcache.OverrideRoot(legacy) {
				t.Fatalf("bundled cache did not select the v2 sibling: got %q, want %q, err=%v", root, bundledcache.OverrideRoot(legacy), err)
			}
			pluginDir, manifest, inventory := bundledPluginFixture(t)
			requireBundledRuntimeBinary(t, pluginDir, manifest)
			_, digest := requireBundledPayloadDigest(t, pluginDir, manifest, inventory)
			plugins, err := MaterializeBundled(nil)
			if err != nil {
				t.Fatal(err)
			}
			got := requireDiscoveredPlugin(t, plugins, manifest.Name).Dir
			if want := pluginContentVersionDir(root, manifest.Name, manifest.Version, digest); got != want {
				t.Fatalf("materialized %q, want %q", got, want)
			}
			for _, path := range []string{legacyLock, legacyPayload} {
				if data, err := os.ReadFile(filepath.Join(path, "sentinel")); err != nil || string(data) != "legacy" {
					t.Fatalf("legacy cache changed at %q: %q, %v", path, data, err)
				}
			}
		})
	}
}

func TestBundledCache_RefusesAliasIntoLegacyGeneration(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	base := filepath.Join(t.TempDir(), "cache")
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", base)
	legacyPlugin := filepath.Join(base, "weft-local")
	if err := os.MkdirAll(legacyPlugin, 0o755); err != nil {
		t.Fatal(err)
	}
	root := base + "-v2"
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(legacyPlugin, filepath.Join(root, "weft-local")); err != nil {
		if runtime.GOOS == "windows" && os.IsPermission(err) {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
	if _, err := MaterializeBundled(nil); err == nil || !strings.Contains(err.Error(), "must not contain symlinks") {
		t.Fatalf("bundled cache did not refuse a legacy alias: %v", err)
	}
}

func TestPruneRemovedPluginCaches_SkipsHeldPlugin(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := t.TempDir()
	payload := filepath.Join(root, "removed-plugin")
	if err := os.Mkdir(payload, 0o755); err != nil {
		t.Fatal(err)
	}
	if held, err := TryWithBundledCacheLock(root, "removed-plugin", func() error {
		return pruneRemovedPluginCaches(nil, root, nil)
	}); err != nil || !held {
		t.Fatalf("pruning with a held plugin: held=%v err=%v", held, err)
	}
	if _, err := os.Stat(payload); err != nil {
		t.Fatalf("pruner deleted the held plugin payload: %v", err)
	}
	if err := pruneRemovedPluginCaches(nil, root, nil); err != nil {
		t.Fatal(err)
	}
	assertPathMissing(t, payload)
	assertFileExists(t, bundledLockPath(root, "removed-plugin"))
}

func TestMaterializeBundled_PrunesRemovedPluginCache(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := bundledCacheOverrideFixture(t)
	pluginDir, manifest, _ := bundledPluginFixture(t)
	requireBundledRuntimeBinary(t, pluginDir, manifest)

	ghostDir := filepath.Join(root, "ghost-plugin")
	ghostLock := filepath.Join(root, "ghost-plugin.lock")
	if err := os.MkdirAll(ghostDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(ghostDir): %v", err)
	}
	if err := os.WriteFile(filepath.Join(ghostDir, "dummy"), []byte("stale"), 0o644); err != nil {
		t.Fatalf("WriteFile(dummy): %v", err)
	}
	if err := os.WriteFile(ghostLock, nil, 0o600); err != nil {
		t.Fatalf("WriteFile(ghostLock): %v", err)
	}

	logger, _ := bundledTestLogger()
	if _, err := MaterializeBundled(logger); err != nil {
		t.Fatalf("MaterializeBundled: %v", err)
	}

	assertPathMissing(t, ghostDir)
	assertFileExists(t, ghostLock)
	assertDirExists(t, pluginNameDir(root, manifest.Name))
}

func TestPruneRemovedPluginCaches_KeepsInInventoryDirs(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	missingRoot := filepath.Join(t.TempDir(), "missing")
	logger, handler := bundledTestLogger()
	if err := pruneRemovedPluginCaches(logger, missingRoot, map[string]bool{"keep": true}); err != nil {
		t.Fatalf("pruneRemovedPluginCaches(missing): %v", err)
	}

	root := t.TempDir()
	for _, name := range []string{"keep", "keep.lock", "ghost", "orphan.lock"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatalf("MkdirAll(%s): %v", name, err)
		}
	}

	if err := pruneRemovedPluginCaches(logger, root, map[string]bool{"keep": true}); err != nil {
		t.Fatalf("pruneRemovedPluginCaches: %v", err)
	}

	assertDirExists(t, filepath.Join(root, "keep"))
	assertDirExists(t, filepath.Join(root, "keep.lock"))
	assertPathMissing(t, filepath.Join(root, "ghost"))
	assertDirExists(t, filepath.Join(root, "orphan.lock"))
	assertFileExists(t, filepath.Join(root, "ghost.lock"))
	if _, ok := handler.findEvent("removed-plugin-cache-eviction"); !ok {
		t.Fatalf("removed-plugin-cache-eviction event not emitted")
	}
}

func assertDirExists(t *testing.T, dirname string) {
	t.Helper()
	info, err := os.Stat(dirname)
	if err != nil {
		t.Fatalf("Stat(%q): %v", dirname, err)
	}
	if !info.IsDir() {
		t.Fatalf("%q is not a directory", dirname)
	}
}

func assertPathMissing(t *testing.T, filename string) {
	t.Helper()
	if _, err := os.Stat(filename); err == nil {
		t.Fatalf("%q exists, want missing", filename)
	} else if !os.IsNotExist(err) {
		t.Fatalf("Stat(%q): %v", filename, err)
	}
}

func TestBundledCacheRoot(t *testing.T) {
	t.Run("override", func(t *testing.T) {
		override := t.TempDir()
		t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", override)
		root, err := BundledCacheRoot()
		if err != nil {
			t.Fatalf("BundledCacheRoot: %v", err)
		}
		if want := override + "-v2"; root != want {
			t.Fatalf("root = %q, want override %q", root, want)
		}
	})

	t.Run("home default", func(t *testing.T) {
		home := allowBundledHomeResolution(t)
		root, err := BundledCacheRoot()
		if err != nil {
			t.Fatalf("BundledCacheRoot: %v", err)
		}
		want := filepath.Join(home, ".weft", "cache", "bundled-plugins-v2")
		if root != want {
			t.Fatalf("root = %q, want home default %q", root, want)
		}
	})

	t.Run("test isolation required", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", "")
		t.Setenv("WEFT_RUNTIME_DIR", "")
		root, err := BundledCacheRoot()
		var isolation *TestIsolationRequiredError
		if root != "" || !errors.As(err, &isolation) {
			t.Fatalf("BundledCacheRoot without isolation: root=%q err=%T %v, want typed refusal", root, err, err)
		}
	})
}

func TestBundledCacheRequiresTestIsolation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, unset := range []bool{false, true} {
		t.Setenv("WEFT_RUNTIME_DIR", "")
		t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", "")
		if unset {
			if err := os.Unsetenv("WEFT_RUNTIME_DIR"); err != nil {
				t.Fatal(err)
			}
			if err := os.Unsetenv("WEFT_BUNDLED_PLUGIN_CACHE"); err != nil {
				t.Fatal(err)
			}
		}
		root, _, err := bundledCacheRoot()
		var isolation *TestIsolationRequiredError
		if root != "" || !errors.As(err, &isolation) {
			t.Fatalf("missing isolation must return typed refusal: root=%q err=%T %v", root, err, err)
		}
		for _, part := range []string{"bundled_cache_test_isolation_required", "WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE", "TestMain"} {
			if !strings.Contains(err.Error(), part) {
				t.Errorf("refusal missing %q: %v", part, err)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".weft", "cache")); !os.IsNotExist(err) {
		t.Fatalf("fallback cache created: %v", err)
	}
}

// allowBundledHomeResolution explicitly redirects HOME for bundled-cache tests.
func allowBundledHomeResolution(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", "")
	previous := bundledCacheTesting
	bundledCacheTesting = func() bool { return false }
	t.Cleanup(func() { bundledCacheTesting = previous })
	return home
}

func TestBundledCacheMarkerCannotAuthorizeHomeFallback(t *testing.T) {
	// A fixture may retain a realistic HOME while stripping the inherited marker
	// and locations. HOME (or a marker alone) never authorizes the home cache.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", "")
	for _, marker := range []string{"1", ""} {
		t.Setenv("GO_WEFT_TEST_ISOLATED", marker)
		if marker == "" {
			if err := os.Unsetenv("GO_WEFT_TEST_ISOLATED"); err != nil {
				t.Fatal(err)
			}
		}
		root, _, err := bundledCacheRoot()
		var isolation *TestIsolationRequiredError
		if root != "" || !errors.As(err, &isolation) {
			t.Fatalf("marker=%q authorized HOME fallback: root=%q err=%v", marker, root, err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".weft")); !os.IsNotExist(err) {
		t.Fatalf("HOME fallback created artifacts: %v", err)
	}
}

// bundledCacheOverrideFixture places both possible cache generations inside one private parent.
func bundledCacheOverrideFixture(t *testing.T) string {
	t.Helper()
	base := filepath.Join(t.TempDir(), "cache")
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", base)
	return base + "-v2"
}
