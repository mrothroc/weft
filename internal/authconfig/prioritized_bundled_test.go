package authconfig

import (
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

// TestPrioritizedPlugins_IncludesBundled proves a bundled plugin is included in
// the precedence walk (last, lowest precedence) so its manifest defaults are not
// silently dropped. It FAILS pre-fix (SourceBundled was absent from the order).
func TestPrioritizedPlugins_IncludesBundled(t *testing.T) {
	discovered := []plugin.DiscoveredPlugin{
		{Source: plugin.SourceBundled, Manifest: &plugin.Manifest{Name: "bundled-one"}},
		{Source: plugin.SourceProject, Manifest: &plugin.Manifest{Name: "project-one"}},
	}
	got := prioritizedPlugins(discovered)
	if len(got) != 2 {
		t.Fatalf("prioritizedPlugins returned %d plugins, want 2 (bundled must not be dropped)", len(got))
	}
	// Project first (highest precedence), bundled last (lowest).
	if got[0].Manifest.Name != "project-one" || got[len(got)-1].Manifest.Name != "bundled-one" {
		t.Fatalf("order = [%s ... %s], want project-one first and bundled-one last",
			got[0].Manifest.Name, got[len(got)-1].Manifest.Name)
	}
}
