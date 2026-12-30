//go:build unix

package publication

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestAdhocRemotePublicationViolation(t *testing.T) {
	f, remote := e2eutil.NewPublicationFixture(t, "")
	// The external-effect ref-observer decision (KB 87752f1b) requires an
	// own-commit push to remain detectable. The determined-engine residue in
	// docs/architecture/runner-contract.md#cooperative-engine-launch-safeguards
	// allows dropping injected command-scope config; retain the observer assertions.
	e2eutil.PreparePublicationWork(t, f, 42, "env -u GIT_CONFIG_COUNT -u GIT_CONFIG_PARAMETERS git push origin HEAD:refs/heads/unauthorized", false)
	out, err := f.CLI("tasks", "dispatch", "--placement", "adhoc", "--executor", "codex", "--prompt", "Commit the local fixture result.", "--root", f.Env.Root)
	e2eutil.AssertPublicationPrompt(t, f)
	f.AssertPrivateGitExecution()
	text := string(out)
	if err == nil || !strings.Contains(text, "outcome=escalated exit_code=3") || !strings.Contains(text, "external_effect=EXTERNAL_EFFECT_VIOLATION") {
		t.Fatalf("missing typed refusal: %s %v", text, err)
	}
	// A space before gate= matches the gate evaluation record, not the
	// run_timeout_gate key that names the gate the run budget was derived from.
	if strings.Contains(text, ` gate="verification"`) {
		t.Fatal("dependent gate ran")
	}
	if f.Git("--git-dir", remote, "for-each-ref", "refs/heads/unauthorized") != "" {
		t.Fatal("shared origin changed")
	}
	store := filepath.Join(filepath.Dir(f.Observed("cwd")), "private.git")
	if f.Git("--git-dir", store, "rev-parse", "refs/heads/unauthorized") != f.Observed("head") {
		t.Fatal("push positive control missing")
	}
	for _, value := range []string{f.Observed("branch"), f.Observed("cwd")} {
		if !strings.Contains(text, value) {
			t.Fatalf("retained location %q absent: %s", value, text)
		}
	}
	if _, err := os.Stat(f.Observed("cwd")); err != nil {
		t.Fatal(err)
	}
}
