//go:build unix

package adhoctest

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/runtimeinputs"
)

// NonProject is a git repository with no .weft marker: the source is
// a repository but not a weft project, so run state must leave it untouched.
func NonProject(t *testing.T) (string, dispatch.Deps) {
	t.Helper()
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	fixtureGitInit(t, root)
	Git(t, root, "config", "user.name", "Fixture")
	Git(t, root, "config", "user.email", "fixture@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "source.txt"), []byte("initial\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "result.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	Git(t, root, "add", ".")
	Git(t, root, "commit", "-qm", "initial")

	engine := &Engine{t: t}
	gates := &ContentGate{}
	a := &dispatch.AdhocDeps{RuntimeInputs: runtimeinputs.Capture(), Capabilities: runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()}, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }, LeaseTiming: &dispatch.AdhocLeaseTiming{TTL: leaseTTL(), RenewalCadence: leaseCadence()}}
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	return root, dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Adhoc: a}
}

func leaseTTL() time.Duration { return time.Minute }

func leaseCadence() time.Duration { return 10 * time.Second }
