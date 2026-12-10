package plugin

import (
	"os"
	"path"
	"testing"
)

// TestDiscoverEmbedded_ListsAllBuiltins locks the contract that
// DiscoverEmbedded surfaces every plugin enumerated in
// embeddedPluginDirs. Adding a new embedded plugin should be a single
// edit to that slice plus a new directory; this test catches a
// regression where a new entry is added but not actually loadable
// (typo in directory name, malformed manifest, etc.).
func TestDiscoverEmbedded_ListsAllBuiltins(t *testing.T) {
	got, err := DiscoverEmbedded()
	if err != nil {
		t.Fatalf("DiscoverEmbedded: %v", err)
	}
	if len(got) != len(embeddedPluginDirs) {
		t.Fatalf("DiscoverEmbedded count = %d, want %d (one per embeddedPluginDirs entry)", len(got), len(embeddedPluginDirs))
	}
	names := make(map[string]bool, len(got))
	for _, dp := range got {
		if dp.Source != SourceEmbedded {
			t.Errorf("plugin %q source = %q, want %q", dp.Manifest.Name, dp.Source, SourceEmbedded)
		}
		if dp.ReadFile == nil {
			t.Errorf("plugin %q has nil ReadFile; bundle assets will not load", dp.Manifest.Name)
		}
		names[dp.Manifest.Name] = true
	}
	for _, want := range []string{"weft-local", "weft-platform", "weft-sdlc"} {
		if !names[want] {
			t.Errorf("DiscoverEmbedded missing %q", want)
		}
	}
}

func TestDiscoverEmbedded_ReadsWithoutRepoWorkingDirectory(t *testing.T) {
	tmp := t.TempDir()
	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatalf("Chdir(%s): %v", tmp, err)
	}
	t.Cleanup(func() { _ = os.Chdir(prev) })

	got, err := DiscoverEmbedded()
	if err != nil {
		t.Fatalf("DiscoverEmbedded from %s: %v", tmp, err)
	}
	for _, dp := range got {
		data, err := dp.ReadFile("plugin.yaml")
		if err != nil {
			t.Errorf("%s ReadFile(plugin.yaml): %v", dp.Manifest.Name, err)
		}
		if len(data) == 0 {
			t.Errorf("%s plugin.yaml is empty", dp.Manifest.Name)
		}
		if _, err := dp.ReadFile(path.Join("..", "plugin.yaml")); err == nil {
			t.Errorf("%s ReadFile traversal unexpectedly succeeded", dp.Manifest.Name)
		}
	}
}

// TestDiscoverEmbedded_PreservesOrder pins the iteration order so the
// CLI's `weft plugin list` and the disabled-plugin precedence in
// app_plugins.go remain deterministic.
func TestDiscoverEmbedded_PreservesOrder(t *testing.T) {
	got, err := DiscoverEmbedded()
	if err != nil {
		t.Fatalf("DiscoverEmbedded: %v", err)
	}
	if len(got) != len(embeddedPluginDirs) {
		t.Fatalf("count mismatch: got %d, want %d", len(got), len(embeddedPluginDirs))
	}
	for i, dp := range got {
		if dp.Manifest.Name != embeddedPluginDirs[i] {
			t.Errorf("order[%d] = %q, want %q", i, dp.Manifest.Name, embeddedPluginDirs[i])
		}
	}
}

// TestDiscoverEmbedded_BundleSkillsValidate ensures every embedded
// plugin's bundle.skills declarations satisfy the Phase 2 manifest
// schema. The shared validateBundle path runs during ParseManifest, so
// this test would catch a malformed skill declaration before runtime.
func TestDiscoverEmbedded_BundleSkillsValidate(t *testing.T) {
	got, err := DiscoverEmbedded()
	if err != nil {
		t.Fatalf("DiscoverEmbedded: %v", err)
	}
	for _, dp := range got {
		if dp.Manifest == nil || dp.Manifest.Bundle == nil {
			continue
		}
		for i, s := range dp.Manifest.Bundle.Skills {
			if s.ID == "" {
				t.Errorf("plugin %q skill[%d] has empty id", dp.Manifest.Name, i)
			}
			if s.Path == "" {
				t.Errorf("plugin %q skill[%d] has empty path", dp.Manifest.Name, i)
			}
			if dp.ReadFile == nil {
				continue
			}
			data, readErr := dp.ReadFile(s.Path)
			if readErr != nil {
				t.Errorf("plugin %q skill[%d] %q: ReadFile(%s) failed: %v", dp.Manifest.Name, i, s.ID, s.Path, readErr)
				continue
			}
			if len(data) == 0 {
				t.Errorf("plugin %q skill[%d] %q: file %s is empty", dp.Manifest.Name, i, s.ID, s.Path)
			}
		}
	}
}
