package e2eutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor/executortest"
)

// These helpers are the fixture content the ad hoc orchestration capstone and the
// Runtime correctness I capstone both need: the evaluated-refusal workflow, the
// two offline engine stubs and the project-local review plugin that rejects an
// already-approved revision. They live here (rather than duplicated in each
// package) so both capstones observe the SAME fixture vocabulary; the thin
// per-scenario dispatch harness stays with its consumer.

// OrchestrationEvaluatedRefusalWorkflow derives the orchestration workflow with
// one design_review binding on design_ready -> design_resume. The binding turns
// the independent reviewer's own verdict into the gate that decides the
// transition, so a rejection is evaluated after the reviewer has published an
// approval. The graph is otherwise identical to OrchestrationWorkflow.
func OrchestrationEvaluatedRefusalWorkflow() string {
	withBinding := strings.Replace(OrchestrationWorkflow,
		"gate_bindings:\n",
		"gate_bindings:\n"+
			"  - transition: {from: design_ready, to: design_resume}\n"+
			"    gate: design_review\n"+
			"    auto: true\n", 1)
	return strings.Replace(withBinding, "gates:\n", "gates:\n  design_review: {}\n", 1)
}

// InstallOrchestrationEngines installs the two shared engine stubs plus a
// deterministic absence of every credential helper, so a credential read fails
// observably instead of silently succeeding on the operator's machine.
func InstallOrchestrationEngines(t *testing.T, bin string) {
	t.Helper()
	executortest.WriteFakeEngine(t, filepath.Join(bin, "codex"), executortest.WithReadinessArgv(strings.ReplaceAll(OrchestrationAuthorEngine, "ENGINE", "codex"), "login", "status"))
	writeOrchestrationFile(t, filepath.Join(bin, "pi"), strings.ReplaceAll(OrchestrationReviewerEngine, "ENGINE", "pi"), 0700)
	for _, name := range []string{"osascript", "security", "gh", "aws", "notify-send", "open"} {
		writeOrchestrationFile(t, filepath.Join(bin, name), "#!/bin/sh\nexit 1\n", 0700)
	}
}

// InstallRejectingReviewPlugin builds test/e2e/testdata/gate-provider and
// installs it as a project-local review plugin. Its design_review handler
// rejects an already-approved revision only when the durable approval replaced
// the pinned input, which is exactly the post-approval continuation the
// Runtime correctness I capstone pins.
func InstallRejectingReviewPlugin(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, ".weft", "plugins", "ao-review")
	const binary = "reject-approved-artifact"
	writeOrchestrationFile(t, filepath.Join(dir, "plugin.yaml"), `name: ao-review
version: 0.1.0
transport: stdio
binary: reject-approved-artifact
components:
  review:
    enabled: true
    handles_gate_types: [design_review]
    config:
      review_kind_by_type:
        design_review: [change]
`, 0600)
	build := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(dir, binary), "./test/e2e/testdata/gate-provider")
	build.Dir = FindRepoRoot()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build review fixture: %v\n%s", err, out)
	}
}

func writeOrchestrationFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}
