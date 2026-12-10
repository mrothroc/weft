//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestM0EnrollmentRootIsOwnProjectUnderMarkedAncestor pins the fixture contract
// that each child's cwd is its own project. It creates a marked ancestor itself
// (an ancestor with .weft), so it fails on every OS and every TMPDIR when the
// child cannot plant its own marker: findProjectRoot then adopts the ancestor
// and the child enrolls that root instead of its own cwd. It drives the same
// child invocation as the production probe (m0RunExecuteEffectChild) with a real
// command, so enrollment actually happens.
func TestM0EnrollmentRootIsOwnProjectUnderMarkedAncestor(t *testing.T) {
	ancestor := m0PhysicalDir(t)
	if err := os.Mkdir(filepath.Join(ancestor, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(ancestor, "project")
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}

	output, _, roots, _ := m0RunExecuteEffectChild(t, cwd, []string{"workspace", "recovery-list"})
	want, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	observed := strings.Split(strings.TrimSpace(string(roots)), "\n")
	for _, got := range observed {
		if got == want {
			return
		}
	}
	t.Fatalf("child interest roots %q, want its own cwd %q (marked ancestor %q)\n%s",
		observed, want, ancestor, output)
}
