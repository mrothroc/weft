//go:build unix

package runcomposition_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

// managedCommitMessageDirective pins the request for a full commit message that
// every managed invocation carries, pool and ad hoc alike: without it engines
// commit a bare subject line on the retained branch.
const managedCommitMessageDirective = "Write a full commit message: a conventional-commit subject (type(scope): summary), a blank line, then a body explaining what changed and why. Follow any commit conventions the repository documents."

// managedProcessHygieneDirective pins the process-hygiene rule every managed
// invocation must carry. It is a test literal so a mutation of the production
// text fails here.
const managedProcessHygieneDirective = "Process hygiene: do not start background load generators or detached processes (no nohup, setsid, disown or trailing &). Never use pkill or killall. Before you finish, stop and reap every process you started, by its PID or process group. Keep scratch files inside the workspace, never under /tmp or another shared directory."

func TestManagedLocalOnlyPromptEveryInvocation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_HOME", filepath.Join(os.Getenv("HOME"), ".weft"))
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	wf := executionTwoStates + "gate_bindings:\n - {transition: {from: alpha, to: beta}, gate: code_review, auto: true}\ngates: {code_review: {}}\n"
	f := nativeComposition(t, wf)
	f.gates.rejectFirst = true
	_, err := f.run(t)
	if err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 3; n++ {
		name := filepath.Join(f.capture, []string{"", "codex-1.stdin", "codex-2.stdin", "codex-3.stdin"}[n])
		input, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, directive := range []string{
			"Keep this run local. Do not push, create remote references, or publish through external services.",
			managedCommitMessageDirective,
			managedProcessHygieneDirective,
		} {
			// The native codex fixture captures the JSON-encoded quest, which
			// escapes the ampersand in the process-hygiene rule.
			decoded := strings.ReplaceAll(string(input), `\u0026`, "&")
			if !strings.Contains(decoded, directive) {
				t.Fatalf("invocation %d lost directive %q: %s", n, directive, input)
			}
		}
	}
	if !strings.Contains(strings.Join(f.argv(t, "codex", 2), " "), "resume author-session") {
		t.Fatal("native retry did not resume")
	}
	if f.gates.calls != 2 {
		t.Fatalf("gate rewind not exercised: %d", f.gates.calls)
	}
}

func TestWorkflowExternalEffectOrdering(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_HOME", filepath.Join(os.Getenv("HOME"), ".weft"))
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	wf := executionTwoStates + "gate_bindings:\n - {transition: {from: alpha, to: beta}, gate: code_review, auto: true}\ngates: {code_review: {}}\n"
	f := nativeComposition(t, wf)
	remote := filepath.Join(t.TempDir(), "remote.git")
	nativeCompositionGit(t, f.root, "init", "--bare", "-q", remote)
	nativeCompositionGit(t, f.root, "remote", "add", "origin", remote)
	// Deliberately bypass cooperative launch configuration to exercise observation.
	if err := os.WriteFile(filepath.Join(f.capture, "effect-2"), []byte("env -u GIT_CONFIG_COUNT git push origin HEAD:refs/heads/forced\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := f.run(t)
	var violation *executor.ExternalEffectViolationError
	if !errors.As(err, &violation) {
		t.Fatalf("resumed-stage push not detected: %v", err)
	}
	if name, code := dispatch.ClassifyOutcome(out, err); name != "escalated" || code != 3 {
		t.Fatalf("outcome=%s/%d %v", name, code, err)
	}
	if f.gates.calls != 1 {
		t.Fatalf("prior passing gate waived observation or dependent gate ran: %d", f.gates.calls)
	}
	if !strings.Contains(strings.Join(f.argv(t, "codex", 2), " "), "resume author-session") {
		t.Fatal("native resume was not exercised")
	}
	visits := f.record(t, out.RunID).StageVisits
	if len(visits) != 2 || visits[0].Status != "complete" || visits[1].Status == "complete" {
		t.Fatalf("violation completed stage: %+v", visits)
	}
}
