// Package resolver builds isolated, neutral workflow resolvers for dispatch fixtures.
package resolver

import (
	"os"
	"path/filepath"
	"testing"

	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
)

// New supplies named fixtures without an active project workflow file.
func New(t testing.TB) *process.ProcessResolver {
	t.Helper()
	provider := process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML})
	resolved, err := process.NewProcessResolver(t.Context(), t.TempDir(), provider)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// Active supplies a workflow file for fixtures with no project lookup port.
func Active(t testing.TB) *process.ProcessResolver {
	t.Helper()
	return ActiveAtRoot(t, t.TempDir())
}

// ActiveAtRoot makes the scheduler and its worker use the same project workflow.
// It keeps any workflow already installed by the test.
func ActiveAtRoot(t testing.TB, root string) *process.ProcessResolver {
	t.Helper()
	active, err := coreprocess.LoadProjectWorkflowFile(root)
	if err != nil {
		t.Fatal(err)
	}
	if active == nil {
		dir := filepath.Join(root, ".weft")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "process.yaml"), []byte(processfixture.SingleStageProcessYAML), 0600); err != nil {
			t.Fatal(err)
		}
	}
	resolved, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}
