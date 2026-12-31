//go:build unix

package runcomposition_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/claude"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// environmentProblemSentenceLiteral pins the composed prompt sentence as a test
// literal so a mutation of the production wording fails here.
const environmentProblemSentenceLiteral = "Report an environment problem only when a required tool, credential, or workspace precondition is missing from the host: print one line `ENVIRONMENT_PROBLEM/v1 <kind> <detail>` with kind `missing_input`, `credential`, `tool_failure`, or `other` and a detail safe to share."

func TestComposedPromptNamesEnvironmentProblemOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_HOME", filepath.Join(os.Getenv("HOME"), ".weft"))
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	f := nativeComposition(t, executionTwoStates)
	if _, err := f.run(t); err != nil {
		t.Fatal(err)
	}
	input, err := os.ReadFile(filepath.Join(f.capture, "codex-1.stdin"))
	if err != nil {
		t.Fatal(err)
	}
	var quest struct {
		Task struct {
			Description string `json:"description"`
		} `json:"task"`
	}
	if err := json.Unmarshal(input, &quest); err != nil {
		t.Fatal(err)
	}
	description := quest.Task.Description
	if cliexec.EnvironmentProblemInstruction != environmentProblemSentenceLiteral {
		t.Fatalf("environment problem sentence changed: %q", cliexec.EnvironmentProblemInstruction)
	}
	if got := strings.Count(description, environmentProblemSentenceLiteral); got != 1 {
		t.Fatalf("composed prompt names the environment problem %d times, want exactly 1:\n%s", got, description)
	}

	// Uncomposed renderers stay free of the managed framing sentence.
	base := &executor.Quest{}
	base.Task.Description = "task body"
	claudePrompt, err := claude.GeneratePrompt(base)
	if err != nil {
		t.Fatal(err)
	}
	for name, rendered := range map[string]string{
		"cliexec": cliexec.BuildQuestPrompt(base),
		"claude":  claudePrompt,
	} {
		if hasManagedGuidance(rendered) {
			t.Fatalf("uncomposed %s renderer gained managed guidance:\n%s", name, rendered)
		}
	}
	// Frozen workflow prompt goldens are uncomposed domain prompts and must
	// remain unchanged by managed framing.
	goldens, err := filepath.Glob("../../../sdlc-contract/workflowprompt/testdata/*.golden")
	if err != nil {
		t.Fatal(err)
	}
	if len(goldens) == 0 {
		t.Fatal("no frozen workflow prompt goldens found")
	}
	for _, path := range goldens {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if hasManagedGuidance(string(data)) {
			t.Errorf("uncomposed golden %s contains managed guidance", filepath.Base(path))
		}
	}
}

const verificationLiteral = "When implementing changes, run scoped tests for the behavior you changed. In workflows with verification, leave the full suite and end-to-end (e2e) tests to the runner's verification gate outside the engine sandbox. The workflow determines which checks run."
const sandboxLiteral = "Sandbox denials of process census, loopback binding or fixture temporary directory creation are not host environment problems. Describe skipped checks in your summary without emitting an environment report for sandbox restrictions alone. Report actual test failures accurately. If the work is complete, finish normally so the runner can evaluate it."

func TestImplementPromptStatesVerificationOwnership(t *testing.T) {
	wf := strings.Replace(executionTwoStates, "executor_action: compose", "executor_action: implement", 1) + `gate_bindings:
 - {transition: {from: alpha, to: beta}, gate: verification, auto: true}
gates: {verification: {}}
`
	f := nativeComposition(t, wf)
	f.gates.rejectFirst = true
	if _, err := runImplementFixture(t, f); err != nil {
		t.Fatal(err)
	}
	if f.gates.calls != 2 {
		t.Fatal("expected verification retry")
	}
	for _, name := range []string{"codex-1.stdin", "codex-2.stdin"} {
		data, err := os.ReadFile(filepath.Join(f.capture, name))
		if err != nil {
			t.Fatal(err)
		}
		var q executor.Quest
		if err := json.Unmarshal(data, &q); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{environmentProblemSentenceLiteral, verificationLiteral, sandboxLiteral} {
			if count := strings.Count(q.Task.Description, want); count != 1 {
				t.Errorf("%s: got %d copies, want one of %q", name, count, want)
			}
		}
	}
}

func hasManagedGuidance(s string) bool {
	return strings.Contains(s, environmentProblemSentenceLiteral) || strings.Contains(s, verificationLiteral) || strings.Contains(s, sandboxLiteral)
}
