package runevidence

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	coreworker "wefthq.dev/weft/core/worker"
)

// reviewGit runs git in dir, failing the test on error.
func reviewGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Review",
		"GIT_AUTHOR_EMAIL=review@example.com",
		"GIT_COMMITTER_NAME=Review",
		"GIT_COMMITTER_EMAIL=review@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// reviewRepo builds a repo with one base commit and returns its root.
func reviewRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reviewGit(t, root, "init", "-q", "-b", "main")
	reviewGit(t, root, "add", ".")
	reviewGit(t, root, "commit", "-qm", "base")
	return root
}

func reviewSnapshot(root, base, head string) *executor.WorkspaceGateSnapshot {
	return &executor.WorkspaceGateSnapshot{Managed: true, ResultRef: executor.WorkspaceResultRef{
		RepositoryCommonDir: filepath.Join(root, ".git"),
		Branch:              "refs/heads/weft/lease/review",
		BaseCommit:          base,
		HeadCommit:          head,
	}}
}

func TestReviewEvaluateEmptyCommitRequiresNoChangeBlock(t *testing.T) {
	root := reviewRepo(t)
	base := reviewGit(t, root, "rev-parse", "HEAD")
	reviewGit(t, root, "commit", "--allow-empty", "-qm", "empty")
	head := reviewGit(t, root, "rev-parse", "HEAD")
	if head == base {
		t.Fatal("fixture did not advance HEAD")
	}

	input := coreworker.WorkflowGateInput{WorkspaceManaged: true, WorkspaceSnapshot: reviewSnapshot(root, base, head)}
	d, err := Evaluate(t.Context(), input)
	if err != nil {
		t.Fatalf("empty interval: %v", err)
	}
	if !d.Unchanged || !d.Missing {
		t.Fatalf("empty commit interval not treated as unchanged: %+v", d)
	}

	input.Artifact = block(validPayload)
	d, err = Evaluate(t.Context(), input)
	if err != nil || d.Missing || d.NoChange == nil || !d.Unchanged {
		t.Fatalf("declared no change on empty interval: %+v %v", d, err)
	}

	// Control: an interval whose head changes a file is not Unchanged.
	if err := os.WriteFile(filepath.Join(root, "base.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reviewGit(t, root, "add", ".")
	reviewGit(t, root, "commit", "-qm", "real change")
	changed := reviewGit(t, root, "rev-parse", "HEAD")
	d, err = Evaluate(t.Context(), coreworker.WorkflowGateInput{WorkspaceManaged: true, WorkspaceSnapshot: reviewSnapshot(root, base, changed)})
	if err != nil || d.Unchanged || d.Missing {
		t.Fatalf("real change misclassified: %+v %v", d, err)
	}
}

// TestReviewEvaluateChangedResultWithNoChangePayload pins the contradiction
// refusal: a managed run that committed real changes must not also declare no
// change. The shared decision flags it and MissingViolation names it, so every
// evidence gate sharing this prerequisite refuses through the same path.
func TestReviewEvaluateChangedResultWithNoChangePayload(t *testing.T) {
	root := reviewRepo(t)
	base := reviewGit(t, root, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "base.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reviewGit(t, root, "add", ".")
	reviewGit(t, root, "commit", "-qm", "real change")
	head := reviewGit(t, root, "rev-parse", "HEAD")

	input := coreworker.WorkflowGateInput{WorkspaceManaged: true, WorkspaceSnapshot: reviewSnapshot(root, base, head), Artifact: block(validPayload)}
	d, err := Evaluate(t.Context(), input)
	if err != nil {
		t.Fatalf("contradicted change: %v", err)
	}
	if d.Unchanged || d.Missing {
		t.Fatalf("changed result misclassified: %+v", d)
	}
	if !d.Contradicted {
		t.Fatalf("changed result with a no-change block was not refused: %+v", d)
	}
	v := MissingViolation(d)
	const want = "managed run committed changes but also printed a no-change block: remove the <weft-no-change> block when the task's files changed"
	if v.Type != "completion_evidence" || v.Severity != "HIGH" || v.Description != want {
		t.Fatalf("contradiction violation = %+v, want type=completion_evidence severity=HIGH message=%q", v, want)
	}
}

func TestReviewEvaluateTreeReadErrorFailsClosed(t *testing.T) {
	snapshot := reviewSnapshot(t.TempDir(), strings.Repeat("a", 40), strings.Repeat("b", 40))
	input := coreworker.WorkflowGateInput{WorkspaceManaged: true, WorkspaceSnapshot: snapshot}
	d, err := Evaluate(t.Context(), input)
	if err == nil {
		t.Fatalf("unreadable interval did not fail closed: %+v", d)
	}
	if d.Missing || d.Unchanged {
		t.Fatalf("error path leaked a decision: %+v", d)
	}
}
