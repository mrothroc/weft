package pluginserver

import "testing"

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
	if layout.Root != f.runtime {
		t.Fatalf("fixture runtime root = %q, want %q", layout.Root, f.runtime)
	}
}
