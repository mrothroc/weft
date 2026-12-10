package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

func runtimeCacheFixture(t *testing.T) (string, runtimepath.Layout) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", "")
	t.Setenv(runtimepath.Env, filepath.Join(t.TempDir(), "pool"))
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	return home, layout
}

func TestBundledCacheRuntimeOverridePrecedence(t *testing.T) {
	_, layout := runtimeCacheFixture(t)
	root, _, err := bundledCacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	if root != layout.BundledCache() {
		t.Fatalf("cache %q, want runtime cache %q", root, layout.BundledCache())
	}
	explicit := t.TempDir()
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", explicit)
	root, overridden, err := bundledCacheRoot()
	if err != nil || root != explicit+"-v2" || !overridden {
		t.Fatalf("explicit precedence: %q %v %v", root, overridden, err)
	}
	home := allowBundledHomeResolution(t)
	root, overridden, err = bundledCacheRoot()
	if err != nil || root != filepath.Join(home, ".weft", "cache", "bundled-plugins-v2") || overridden {
		t.Fatalf("legacy cache: %q %v %v", root, overridden, err)
	}
}

func TestBundledCacheRuntimeOverrideMaterialization(t *testing.T) {
	home, layout := runtimeCacheFixture(t)
	plugin, manifest, inventory := bundledPluginFixture(t)
	present, _, err := bundledRuntimeBinaryPresent(plugin, manifest)
	if err != nil || !present {
		t.Fatalf("required bundled binary unavailable: %v; run make build", err)
	}
	logger, _ := bundledTestLogger()
	found, err := materializeOne(logger, plugin, manifest, inventory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(found.Dir); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(layout.BundledCache(), found.Dir)
	if err != nil || rel == ".." || filepath.IsAbs(rel) || len(rel) >= 3 && rel[:3] == "../" {
		t.Fatalf("cache escaped: %s", found.Dir)
	}
	info, err := os.Lstat(layout.Root)
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("private runtime root not created: %v %v", info, err)
	}
	marker, err := readMarker(found.Dir)
	if err != nil || marker == nil || marker.ContentDigest == "" {
		t.Fatalf("no cold marker: %+v %v", marker, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".weft")); !os.IsNotExist(err) {
		t.Fatalf("cache wrote HOME: %v", err)
	}
}

func TestBundledCacheRuntimeOverrideRefusesAliases(t *testing.T) {
	for _, child := range []string{"workers", "cache", "workspaces", "worktree-prune-reports", "cache/bundled-plugins-v2/plugin"} {
		t.Run(child, func(t *testing.T) {
			home, layout := runtimeCacheFixture(t)
			if err := runtimepath.EnsureRoot(layout); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(layout.Root, filepath.FromSlash(child))
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			target := t.TempDir()
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			if _, err := MaterializeBundled(nil); err == nil {
				t.Fatal("materializer accepted directory alias")
			}
			entries, err := os.ReadDir(target)
			if err != nil || len(entries) != 0 {
				t.Fatalf("alias target modified: %v %v", entries, err)
			}
			if _, err := os.Stat(filepath.Join(home, ".weft")); !os.IsNotExist(err) {
				t.Fatalf("HOME modified: %v", err)
			}
		})
	}
}

func TestBundledCacheRuntimeOverrideWarmReuse(t *testing.T) {
	home, layout := runtimeCacheFixture(t)
	plugin, manifest, inventory := bundledPluginFixture(t)
	present, _, err := bundledRuntimeBinaryPresent(plugin, manifest)
	if err != nil || !present {
		t.Fatalf("required bundled binary unavailable: %v", err)
	}
	logger, _ := bundledTestLogger()
	found, err := materializeOne(logger, plugin, manifest, inventory)
	if err != nil {
		t.Fatal(err)
	}
	marker, err := readMarker(found.Dir)
	if err != nil || marker == nil {
		t.Fatalf("missing marker: %v", err)
	}
	old := time.Now().Add(-3 * bundledContentVersionTTL)
	marker.LastUsedAt = old
	if err := writeMarker(found.Dir, marker); err != nil {
		t.Fatal(err)
	}
	expired := filepath.Join(filepath.Dir(found.Dir), "expired")
	if err := os.Mkdir(expired, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(expired, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := materializeOne(logger, plugin, manifest, inventory); err != nil {
		t.Fatal(err)
	}
	marker, err = readMarker(found.Dir)
	if err != nil || marker == nil || !marker.LastUsedAt.Equal(old) {
		t.Fatalf("warm marker changed: %v", err)
	}
	// The existing eviction policy runs after extraction; exercise its shared
	// runtime destination explicitly rather than claiming the warm hit evicts.
	evictExpiredVersions(logger, filepath.Dir(found.Dir), filepath.Base(found.Dir), bundledContentVersionTTL)
	if _, err := os.Stat(expired); !os.IsNotExist(err) {
		t.Fatalf("expired sibling retained: %v", err)
	}
	if _, err := os.Stat(layout.BundledCache()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".weft")); !os.IsNotExist(err) {
		t.Fatalf("HOME modified: %v", err)
	}
}

func TestPluginRuntimeOverrideEnvironment(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(runtimepath.Env, filepath.Join(t.TempDir(), "pool"))
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("WEFT_LEAK_PROBE", "not-a-path-secret")
	for _, mode := range []PluginEnvMode{EnvModeEnforce, EnvModeObserve} {
		for i := 0; i < 2; i++ {
			out := filepath.Join(t.TempDir(), "env.txt")
			transport := NewStdioTransportWithMode(writeEnvDumpScript(t, out), "runtime-env", mode)
			t.Cleanup(func() { _ = transport.Close() })
			env := readChildEnvKeys(t, transport, out)
			for _, key := range []string{runtimepath.Env, "WEFT_BUNDLED_PLUGIN_CACHE"} {
				if env[key] != os.Getenv(key) {
					t.Fatalf("%s missing in %s fresh child %d", key, mode, i)
				}
			}
			if mode == EnvModeEnforce && env["WEFT_LEAK_PROBE"] != "" {
				t.Fatal("credential-like ambient value leaked")
			}
		}
	}
}

func TestPluginRuntimeOverrideRecovery(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(runtimepath.Env, filepath.Join(t.TempDir(), "pool"))
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("WEFT_PLUGIN_ENV_MODE", "enforce")
	t.Setenv("WEFT_LEAK_PROBE", "secret")
	dir := t.TempDir()
	script, output := filepath.Join(dir, "child.sh"), filepath.Join(dir, "env.txt")
	body := "printf '%s\\n' \"$WEFT_RUNTIME_DIR\" \"$WEFT_BUNDLED_PLUGIN_CACHE\" \"$WEFT_LEAK_PROBE\" > \"$1\"\nread line\nprintf '%s\\n' '{\"type\":\"init_response\",\"name\":\"runtime-fixture\",\"version\":\"1.0.0\",\"protocol_version\":\"1.0\",\"components\":[\"gates\"]}'\ncat >/dev/null\n"
	if err := os.WriteFile(script, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	rt := NewRecoverableTransport("/bin/sh", DefaultRecoveryConfig(), script, output)
	t.Cleanup(func() { _ = rt.Close() })
	if err := rt.StartForHandshake(); err != nil {
		t.Fatal(err)
	}
	observed := func() {
		t.Helper()
		want := os.Getenv(runtimepath.Env) + "\n" + os.Getenv("WEFT_BUNDLED_PLUGIN_CACHE") + "\n\n"
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			data, err := os.ReadFile(output)
			if err == nil && strings.Count(string(data), "\n") == 3 {
				if string(data) != want {
					t.Fatalf("recovered child paths = %q, want %q", data, want)
				}
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("child did not report its environment")
	}
	observed()
	if err := os.Remove(output); err != nil {
		t.Fatal(err)
	}
	if err := rt.restartIdle(); err != nil {
		t.Fatal(err)
	}
	observed()
}
