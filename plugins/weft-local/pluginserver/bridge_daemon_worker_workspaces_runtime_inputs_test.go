package pluginserver

import (
	"path/filepath"
	"testing"
)

// TestWorkspacePruneFixtureComposesRuntimeInputs pins that a fixture-built
// plugin carries production-shaped runtime inputs: the worker resolves a layout
// under the fixture HOME instead of failing with an empty HOME, so its startup
// and periodic worktree prune can run.
func TestWorkspacePruneFixtureComposesRuntimeInputs(t *testing.T) {
	f := newWorkspacePruneFixture(t)
	layout, err := f.plugin.RuntimeInputs().Layout()
	if err != nil {
		t.Fatalf("fixture plugin runtime inputs do not resolve: %v", err)
	}
	// The fixture's runtime root is symlink-resolved (macOS /var is a link to
	// /private/var); the captured HOME keeps the environment's spelling.
	home, err := filepath.EvalSymlinks(filepath.Dir(filepath.Dir(layout.Root)))
	if err != nil {
		t.Fatalf("fixture plugin runtime HOME does not exist: %v", err)
	}
	if got := filepath.Join(home, ".weft", "runtime"); got != f.runtime {
		t.Fatalf("fixture runtime root = %q (resolved %q), want %q", layout.Root, got, f.runtime)
	}
}
