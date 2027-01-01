//go:build darwin || linux

package foregroundtest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/worker"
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

const adhocPromptCommitRule = "Commit your changes locally on the current branch; do not push."

// adhocPromptCommitMessageRule pins the engine-facing request for a full
// commit message, so a retained branch does not arrive with a bare subject.
const adhocPromptCommitMessageRule = "Write a full commit message: a conventional-commit subject (type(scope): summary), a blank line, then a body explaining what changed and why. Follow any commit conventions the repository documents."

// adhocPromptProcessRule pins the process-hygiene rule every managed
// invocation carries. It is a test literal so a mutation of the production
// text fails here.
const adhocPromptProcessRule = "Process hygiene: do not start background load generators or detached processes (no nohup, setsid, disown or trailing &). Never use pkill or killall. Before you finish, stop and reap every process you started, by its PID or process group. Keep scratch files inside the workspace, never under /tmp or another shared directory."

func TestAdhocPromptIncludesLocalCommitRule(t *testing.T) {
	testAdhocPromptIncludesLocalCommitRule(t, "")
}

func TestAdhocWorkflowPromptIncludesLocalCommitRule(t *testing.T) {
	const workflow = `process: {name: prompt-fixture}
initial: work
states:
  - name: work
    executor_action: compose
    prompt_template: |
      This is the workflow stage instruction.
%s  - {name: done, terminal: true, terminal_kind: success}
transitions:
  - {from: work, to: [done]}
`
	t.Run("current", func(t *testing.T) {
		testAdhocPromptIncludesLocalCommitRule(t, strings.Replace(workflow, "%s", "", 1))
	})
	t.Run("legacy", func(t *testing.T) {
		testAdhocPromptIncludesLocalCommitRule(t, strings.Replace(workflow, "%s", "      "+adhocPromptCommitRule+"\n", 1))
	})
}

func testAdhocPromptIncludesLocalCommitRule(t *testing.T, workflow string) {
	t.Helper()
	out := singleShotCommandFixture(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clifixture.Git(t, root, "init", "-q", "-b", "main")
	clifixture.SettingsWrite(t, filepath.Join(root, ".gitignore"), ".weft/daemon.db*\n")
	if workflow != "" {
		if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
			t.Fatal(err)
		}
		clifixture.SettingsWrite(t, filepath.Join(root, ".weft", "process.yaml"), workflow)
	}
	clifixture.Git(t, root, "add", ".")
	clifixture.Git(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}

	engineDir := t.TempDir()
	binary := filepath.Join(engineDir, "pi")
	capture := filepath.Join(engineDir, "prompt.txt")
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
set -eu
cat > "${0%/*}/prompt.txt"
printf 'fixture result\n' > result.txt
git add result.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false \
    -c maintenance.auto=false commit -qm fixture
`+executortest.PiStreamScript(executortest.PiSuccess("fixture complete")))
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

	const request = "Write the fixture result."
	tasksDispatchCmd.SetArgs([]string{"--placement", "adhoc", "--prompt", request, "--executor", "fixture", "--root", root})
	dispatchErr := tasksDispatchCmd.Execute()
	// The captured stdin is the witness for prompt delivery. Report the dispatch
	// outcome if the engine never produced that witness.
	prompt, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("read fake engine prompt: %v (dispatch: %v)\n%s", err, dispatchErr, out.String())
	}
	if !strings.Contains(string(prompt), request) {
		t.Fatalf("fake engine prompt omitted the dispatch request:\n%s", prompt)
	}
	if workflow != "" && !strings.Contains(string(prompt), "This is the workflow stage instruction.") {
		t.Fatalf("fake engine prompt omitted the workflow stage instruction:\n%s", prompt)
	}
	for _, rule := range []string{adhocPromptCommitRule, adhocPromptCommitMessageRule, adhocPromptProcessRule} {
		if count := strings.Count(string(prompt), rule); count != 1 {
			t.Fatalf("fake engine prompt contains %d copies of %q, want one:\n%s", count, rule, prompt)
		}
	}
}
