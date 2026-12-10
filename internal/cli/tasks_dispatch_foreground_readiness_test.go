//go:build darwin || linux

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type cliUnavailableProbeAdapter struct{ calls int }

func (a *cliUnavailableProbeAdapter) Execute(context.Context, string, *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	return nil, errors.New("probe adapter must not execute")
}

func (a *cliUnavailableProbeAdapter) ProbeReadiness(context.Context) (iexecutor.Readiness, error) {
	a.calls++
	return iexecutor.ReadinessUnavailable, nil
}

// sourceTreeDigest records every regular file under root so a refusal can be
// shown byte-identical.
func sourceTreeDigest(t *testing.T, root string) string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		raw, err := os.ReadFile(path) // #nosec G122 -- reads files beneath this test's own t.TempDir.
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		lines = append(lines, rel+"="+hex.EncodeToString(sum[:]))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// TestForegroundReadinessRefusalCreatesNoRuntimeState proves the foreground app
// resolves the store root without creating it, and that an ENGINE_AUTH_UNAVAILABLE
// refusal leaves both the non-project source and the runtime root untouched.
func TestForegroundReadinessRefusalCreatesNoRuntimeState(t *testing.T) {
	singleShotCommandFixture(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cliFixtureGit(t, root, "init", "-q", "-b", "main")
	settingsWrite(t, filepath.Join(root, "source.txt"), "initial\n")
	settingsWrite(t, filepath.Join(root, "result.txt"), "")
	settingsWrite(t, filepath.Join(root, ".gitignore"), ".weft/\n")
	cliFixtureGit(t, root, "add", ".")
	cliFixtureGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")

	inputs := runtimepath.CaptureProcess()
	resolved, err := adhocstate.Resolve(t.Context(), inputs.Paths, root)
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.Runtime {
		t.Fatalf("fixture source must be non-project: %+v", resolved)
	}

	// The foreground app boot must resolve, not create, the keyed runtime store.
	application, err := newForegroundApp(t.Context(), root, inputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(resolved.StoreRoot); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("foreground app boot created the keyed runtime store: %v", statErr)
	}
	if err := application.Close(); err != nil {
		t.Fatal(err)
	}

	// CLI-level readiness refusal. The engine's probe reports unavailable before
	// any admission or store effect.
	before := sourceTreeDigest(t, root)
	adapter := &cliUnavailableProbeAdapter{}
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("probe", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return adapter, nil })
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "probe", MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	adhoc := &dispatch.AdhocDeps{
		RuntimeInputs: runtimepath.Capture(),
		Capabilities:  runcomposition.Capabilities{Gates: &cliFixtureGate{}, Prompts: worker.DefaultPromptContextExtractor()},
		EngineFactory: func(string) (executor.RuntimeEngine, error) { return nil, errors.New("probe adapter must not execute") },
		LeaseTiming:   &dispatch.AdhocLeaseTiming{TTL: time.Minute, RenewalCadence: 10 * time.Second},
	}
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool := mcp.NewDaemonToolWithDeps(registry, mcp.DaemonToolDeps{ProjectRoot: root, Adhoc: adhoc, ProcessResolver: resolver})
	previous := tasksDispatchInvokerFactory
	tasksDispatchInvokerFactory = func() (dispatchInvoker, error) { return tool, nil }
	t.Cleanup(func() { tasksDispatchInvokerFactory = previous })

	var out strings.Builder
	tasksDispatchCmd.SetOut(&out)
	tasksDispatchCmd.SetErr(&out)
	tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture", "--placement", "adhoc", "--executor", "fixture", "--root", root})
	err = tasksDispatchCmd.Execute()
	var exit *DispatchExitError
	if !errors.As(err, &exit) || exit.Outcome != "refused" || exit.Code != 2 {
		t.Fatalf("want refused/2, got %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "ENGINE_AUTH_UNAVAILABLE") {
		t.Fatalf("refusal line omits ENGINE_AUTH_UNAVAILABLE:\n%s", out.String())
	}
	if adapter.calls != 1 {
		t.Fatalf("probe calls = %d, want exactly 1", adapter.calls)
	}
	if after := sourceTreeDigest(t, root); after != before {
		t.Fatalf("readiness refusal changed the source tree:\nbefore=%s\nafter=%s", before, after)
	}
	if _, statErr := os.Stat(resolved.StoreRoot); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("readiness refusal created the keyed runtime store: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(root, ".weft")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("readiness refusal created the source .weft: %v", statErr)
	}
}
