package plugin

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMaterializeBundled_VerifiedReuseWritesNothing(t *testing.T) {
	for _, runtime := range []bool{false, true} {
		name := "explicit"
		if runtime {
			name = "runtime"
		}
		t.Run(name, func(t *testing.T) {
			var root string
			if runtime {
				_, layout := runtimeCacheFixture(t)
				root = layout.BundledCache()
			} else {
				t.Setenv("WEFT_RUNTIME_DIR", "")
				root = bundledCacheOverrideFixture(t)
			}
			plugin, manifest, inventory := bundledPluginFixture(t)
			present, _, err := bundledRuntimeBinaryPresent(plugin, manifest)
			if err != nil || !present {
				t.Fatalf("real bundled binary required: present=%v err=%v", present, err)
			}
			found, err := MaterializeBundled(nil)
			if err != nil || len(found) == 0 {
				t.Fatalf("cold materialization: %v %v", found, err)
			}
			_, short := requireBundledPayloadDigest(t, plugin, manifest, inventory)
			entry := pluginContentVersionDir(root, manifest.Name, manifest.Version, short)
			marker := filepath.Join(entry, materializedMarkerName)
			// Warm verification must not perform unrelated cache maintenance either.
			ghost := filepath.Join(root, "obsolete-plugin")
			if err := os.Mkdir(ghost, 0755); err != nil {
				t.Fatal(err)
			}
			paths := []string{marker, entry, filepath.Dir(entry), root, bundledLockPath(root, manifest.Name)}
			baseline := map[string]os.FileInfo{}
			old := time.Unix(1000000000, 0)
			for _, path := range paths {
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				baseline[path] = info
			}
			before, err := os.ReadFile(marker)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if _, err := MaterializeBundled(nil); err != nil {
					t.Fatal(err)
				}
				if _, err := materializeOne(nil, plugin, manifest, inventory); err != nil {
					t.Fatal(err)
				}
				after, err := os.ReadFile(marker)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(before, after) {
					t.Errorf("warm call %d changed marker bytes", i)
				}
				for _, path := range paths {
					info, err := os.Stat(path)
					if err != nil {
						t.Fatal(err)
					}
					prior := baseline[path]
					if !info.ModTime().Equal(prior.ModTime()) || info.Mode() != prior.Mode() || !os.SameFile(info, prior) {
						t.Errorf("warm call %d changed metadata %s: mtime %s -> %s", i, path, prior.ModTime(), info.ModTime())
					}
				}
				if _, err := os.Stat(ghost); err != nil {
					t.Errorf("warm call removed unrelated directory: %v", err)
				}
			}
		})
	}
}

func TestMaterializeBundled_RepairWritesAndCleansSiblings(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := bundledCacheOverrideFixture(t)
	plugin, manifest, inventory := bundledPluginFixture(t)
	present, _, err := bundledRuntimeBinaryPresent(plugin, manifest)
	if err != nil || !present {
		t.Fatalf("real bundled binary required: %v %v", present, err)
	}
	found, err := materializeOne(nil, plugin, manifest, inventory)
	if err != nil {
		t.Fatal(err)
	}
	marker, err := readMarker(found.Dir)
	if err != nil || marker == nil {
		t.Fatalf("cold marker missing: %v", err)
	}
	old := time.Now().Add(-3 * bundledContentVersionTTL)
	marker.LastUsedAt = old
	if err := writeMarker(found.Dir, marker); err != nil {
		t.Fatal(err)
	}
	expired := filepath.Join(filepath.Dir(found.Dir), "expired")
	ghost := filepath.Join(root, "obsolete-plugin")
	for _, path := range []string{expired, ghost} {
		if err := os.Mkdir(path, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(found.Dir, "plugin.yaml"), []byte("broken"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := MaterializeBundled(nil); err != nil {
		t.Fatal(err)
	}
	marker, err = readMarker(found.Dir)
	if err != nil || marker == nil || !marker.LastUsedAt.After(old) {
		t.Fatalf("repair did not write marker: %+v %v", marker, err)
	}
	for _, path := range []string{expired, ghost} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("repair did not clean %s: %v", path, err)
		}
	}
	digest, _ := requireBundledPayloadDigest(t, plugin, manifest, inventory)
	valid, _, err := materializedCacheValid(plugin, manifest, found.Dir, marker, inventory, digest)
	if err != nil || !valid {
		t.Fatalf("repair not valid: %v %v", valid, err)
	}
}
