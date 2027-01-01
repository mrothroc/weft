//go:build darwin || linux

package foregroundtest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/cli/internal/testaccess"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/pi"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/clifixture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

var promptCaptureEngine = `#!/bin/sh
set -eu
cat > "${0%/*}/prompt.txt"
printf 'fixture result\n' > result.txt
git add result.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false \
    -c maintenance.auto=false commit -qm fixture
` + executortest.PiStreamScript(executortest.PiSuccess("fixture complete"))

var promptSleepEngine = `#!/bin/sh
set -eu
sleep 5
printf 'late result\n' > result.txt
` + executortest.PiStreamScript(executortest.PiSuccess("late"))

// adhocPromptSourceFixture wires the registered CLI command onto a real ad hoc
// tool with a fake pi engine, so a prompt written to the engine's stdin is the
// witness for the prompt source under test.
func adhocPromptSourceFixture(t *testing.T, script string) (root, capture string) {
	t.Helper()
	singleShotCommandFixture(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clifixture.Git(t, root, "init", "-q", "-b", "main")
	clifixture.SettingsWrite(t, filepath.Join(root, ".gitignore"), ".weft/daemon.db*\n")
	if err := os.WriteFile(filepath.Join(root, "result.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	clifixture.Git(t, root, "add", ".")
	clifixture.Git(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	engineDir := t.TempDir()
	binary := filepath.Join(engineDir, "pi")
	capture = filepath.Join(engineDir, "prompt.txt")
	executortest.WriteFakeEngine(t, binary, script)
	registry := executor.NewExecutorRegistry()
	registry.RegisterAdapter("pi", pi.NewAdapterFactory(nil))
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{{Name: "fixture", Adapter: "pi", BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	installCLIFixtureTool(t, mcp.DaemonToolDeps{
		ProjectRoot: root, ProcessResolver: resolver,
		Adhoc: &dispatch.AdhocDeps{
			RuntimeInputs: runtimepath.Capture(),
			Capabilities:  runcomposition.Capabilities{Gates: &clifixture.Gate{}, Prompts: worker.DefaultPromptContextExtractor()},
			EngineFactory: runcomposition.EngineFactoryFromRegistry(registry),
		},
	})
	return root, capture
}

func requireRefusalReason(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want refusal %s, got nil", want)
	}
	var coded interface{ ReasonCode() string }
	if !errors.As(err, &coded) || coded.ReasonCode() != want {
		t.Fatalf("error %v carries reason %v, want %s", err, coded, want)
	}
}

// TestTasksDispatchAdhocPromptFileStdinAndTimeout is the acceptance test for
// ad hoc prompt sources and the per-run timeout: a prompt file, a stdin prompt,
// a conflicting --prompt/--prompt-file refusal, a non-positive or unparsable
// timeout refusal, and a per-run timeout that expires and surfaces the terminal
// run_timeout outcome.
func TestTasksDispatchAdhocPromptFileStdinAndTimeout(t *testing.T) {
	const request = "Summarize the repository layout in layout-notes.md."

	t.Run("prompt-file", func(t *testing.T) {
		root, capture := adhocPromptSourceFixture(t, promptCaptureEngine)
		brief := filepath.Join(t.TempDir(), "brief.md")
		if err := os.WriteFile(brief, []byte(request), 0600); err != nil {
			t.Fatal(err)
		}
		tasksDispatchCmd.SetArgs([]string{"--placement", "adhoc", "--prompt-file", brief, "--executor", "fixture", "--root", root})
		if err := tasksDispatchCmd.Execute(); err != nil {
			t.Fatalf("prompt-file dispatch failed: %v", err)
		}
		prompt, err := os.ReadFile(capture)
		if err != nil {
			t.Fatalf("read fake engine prompt: %v", err)
		}
		if !strings.Contains(string(prompt), request) {
			t.Fatalf("engine prompt omitted the file brief:\n%s", prompt)
		}
	})

	t.Run("prompt-file-stdin", func(t *testing.T) {
		root, capture := adhocPromptSourceFixture(t, promptCaptureEngine)
		previous := tasksDispatchCmd.InOrStdin()
		t.Cleanup(func() { tasksDispatchCmd.SetIn(previous) })
		tasksDispatchCmd.SetIn(strings.NewReader(request))
		tasksDispatchCmd.SetArgs([]string{"--placement", "adhoc", "--prompt-file", "-", "--executor", "fixture", "--root", root})
		if err := tasksDispatchCmd.Execute(); err != nil {
			t.Fatalf("stdin dispatch failed: %v", err)
		}
		prompt, err := os.ReadFile(capture)
		if err != nil {
			t.Fatalf("read fake engine prompt: %v", err)
		}
		if !strings.Contains(string(prompt), request) {
			t.Fatalf("engine prompt omitted the stdin brief:\n%s", prompt)
		}
	})

	t.Run("prompt-and-prompt-file-conflict", func(t *testing.T) {
		root, capture := adhocPromptSourceFixture(t, promptCaptureEngine)
		brief := filepath.Join(t.TempDir(), "brief.md")
		if err := os.WriteFile(brief, []byte(request), 0600); err != nil {
			t.Fatal(err)
		}
		tasksDispatchCmd.SetArgs([]string{"--placement", "adhoc", "--prompt", "literal", "--prompt-file", brief, "--executor", "fixture", "--root", root})
		requireRefusalReason(t, tasksDispatchCmd.Execute(), dispatch.ReasonPromptSourceConflict)
		if _, err := os.Stat(capture); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("engine ran despite the prompt-source conflict (stat=%v)", err)
		}
	})

	t.Run("timeout-invalid", func(t *testing.T) {
		root, _ := adhocPromptSourceFixture(t, promptCaptureEngine)
		for _, value := range []string{"0", "-1s", "nonsense", ""} {
			timeout := value
			tasksDispatchCmd.SetArgs([]string{"--placement", "adhoc", "--prompt", "literal", "--timeout", timeout, "--executor", "fixture", "--root", root})
			requireRefusalReason(t, tasksDispatchCmd.Execute(), dispatch.ReasonTimeoutInvalid)
		}
	})

	t.Run("timeout-expires", func(t *testing.T) {
		root, _ := adhocPromptSourceFixture(t, promptSleepEngine)
		tasksDispatchCmd.SetContext(execproc.WithProcessIdentityProbe(t.Context(), deadlineProbe{}))
		tasksDispatchCmd.SetArgs([]string{"--placement", "adhoc", "--prompt", request, "--timeout", "3s", "--executor", "fixture", "--root", root})
		err := tasksDispatchCmd.Execute()
		var exit *cli.DispatchExitError
		if !errors.As(err, &exit) || exit.Outcome != "run_timeout" || exit.Code != 5 {
			t.Fatalf("err = %v, want run_timeout exit 5", err)
		}
	})
}

// TestTasksDispatchAdhocFlagsRefusedForPoolAndNamed proves the prompt-source
// and timeout flags are ad hoc only: pool and named placements refuse them with
// DISPATCH_FLAG_UNSUPPORTED before any enqueue effect.
func TestTasksDispatchAdhocFlagsRefusedForPoolAndNamed(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"pool-prompt-file", []string{"--placement", "pool", "--prompt-file", "/tmp/brief.md", "--project-id", "p"}},
		{"pool-timeout", []string{"--placement", "pool", "--prompt", "literal", "--timeout", "5m", "--project-id", "p"}},
		{"named-prompt-file", []string{"--placement", "edge-1", "--prompt-file", "/tmp/brief.md"}},
		{"named-timeout", []string{"--placement", "edge-1", "--prompt", "literal", "--timeout", "5m"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			singleShotCommandFixture(t)
			pool := &clifixture.PoolTripwire{}
			cli.BindDispatchForTest(testaccess.New(), t.Cleanup, pool)
			tasksDispatchCmd.SetArgs(tc.args)
			requireRefusalReason(t, tasksDispatchCmd.Execute(), dispatch.ReasonFlagUnsupported)
			if pool.Calls != 0 {
				t.Fatalf("refused flag reached the pool invoker %d times", pool.Calls)
			}
		})
	}
}
