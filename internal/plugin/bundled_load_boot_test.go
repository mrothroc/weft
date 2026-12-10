package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/config"
)

func TestBundledLoad_ResolvesThroughUnifiedLoadPath(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	isolateHome(t)
	cacheRoot := bundledCacheOverrideFixture(t)

	bundledName := bundledManifestName(t)
	pluginDir, manifest, _ := bundledPluginFixture(t)
	requireBundledRuntimeBinary(t, pluginDir, manifest)
	withoutEmbeddedPluginNamed(t, bundledName)

	discovered, err := DiscoverEnabled(t.TempDir(), &config.Config{})
	if err != nil {
		t.Fatalf("DiscoverEnabled: %v", err)
	}

	var bundledDP DiscoveredPlugin
	found := false
	for _, dp := range discovered {
		if dp.Manifest == nil || dp.Manifest.Name != bundledName {
			continue
		}
		bundledDP = dp
		found = true
		break
	}
	if !found {
		t.Fatalf("bundled plugin %q not discovered", bundledName)
	}
	if bundledDP.Source != SourceBundled {
		t.Fatalf("DiscoveredPlugin source = %q, want %q", bundledDP.Source, SourceBundled)
	}
	if bundledDP.Dir == "" {
		t.Fatalf("DiscoveredPlugin Dir is empty")
	}
	if !bundledLoadPathUnder(bundledDP.Dir, cacheRoot) {
		t.Fatalf("DiscoveredPlugin Dir = %q, want under cache root %q", bundledDP.Dir, cacheRoot)
	}

	pm := NewPluginManager()
	if err := pm.Load([]DiscoveredPlugin{bundledDP}); err != nil {
		t.Fatalf("Load: %v", err)
	}
	t.Cleanup(func() {
		_ = pm.Close()
	})

	mp, ok := pm.GetPlugin(bundledName)
	if !ok {
		t.Fatalf("plugin %q was not registered by Load", bundledName)
	}
	if mp.Discovered.Source != SourceBundled {
		t.Fatalf("loaded plugin source = %q, want %q", mp.Discovered.Source, SourceBundled)
	}
	if mp.Discovered.Dir != bundledDP.Dir {
		t.Fatalf("loaded plugin Dir = %q, want discovered cache dir %q", mp.Discovered.Dir, bundledDP.Dir)
	}
	if !bundledLoadPathUnder(mp.Discovered.Dir, cacheRoot) {
		t.Fatalf("loaded plugin Dir = %q, want under cache root %q", mp.Discovered.Dir, cacheRoot)
	}

	// Load resolves stdio binaries during handle construction. If the bundled
	// manifest's binary is not present in the materialized cache or PATH, Load
	// still inserts the handle in StateFailed so callers can observe the exact
	// SourceBundled + cache Dir provenance. When resolution succeeds, the handle
	// must be startable through the normal RecoverableTransport path; this test
	// deliberately does not start or handshake the process.
	if mp.State != StateFailed {
		if mp.Transport == nil {
			t.Fatalf("loaded plugin state = %q but Transport is nil", mp.State)
		}
		if _, ok := mp.Transport.(*RecoverableTransport); !ok {
			t.Fatalf("transport type = %T, want *RecoverableTransport", mp.Transport)
		}
	}

	t.Logf("bundled plugin %q reached Load with source=%s dir=%s state=%s transport=%T", bundledName, mp.Discovered.Source, mp.Discovered.Dir, mp.State, mp.Transport)
}

func bundledLoadPathUnder(p, root string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != "." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && rel != ".."
}
