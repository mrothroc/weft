package docregions

import (
	"context"
	"testing"
)

// A paranoid double-run over an empty registry verifies nothing, so it must fail
// closed. Single-pass verify deliberately stays permissive: it backs the compiled
// docs_current transition gate, which runs in projects where declaring no
// generators is legitimate.
func TestVerify_ParanoidRefusesAnEmptyRegistry(t *testing.T) {
	root := newGitRepo(t)
	writeFile(t, root, "docs/a.md", "# Doc\n\nno generated regions\n", 0o644)
	gitAdd(t, root, "docs/a.md")
	writeRegistry(t, root, "version: 1\ngenerators: {}\n")

	single := Verify(context.Background(), root, Options{})
	if single.ExitCode != ExitCurrent {
		t.Fatalf("single-pass verify with an empty registry = %+v, want ExitCurrent", single)
	}

	paranoid := Verify(context.Background(), root, Options{Paranoid: true})
	if paranoid.ExitCode != ExitPolicy {
		t.Fatalf("paranoid verify with an empty registry = %+v, want ExitPolicy", paranoid)
	}
	if !hasFinding(paranoid.Findings, "empty_generator_registry") {
		t.Fatalf("paranoid verify with an empty registry = %+v, want empty_generator_registry", paranoid)
	}
}
