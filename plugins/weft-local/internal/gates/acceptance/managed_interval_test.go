package acceptance

import (
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func intervalHead(t *testing.T, root string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "-C", root, "rev-parse", "HEAD") // #nosec G204 -- test fixture root and fixed args.
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}
func TestManagedAcceptanceUsesPinnedIntervalAndRefusesGitFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := gitFixture(t)
	runGitCmd(t, root, "checkout", "-qb", "feature")
	writeFile(t, filepath.Join(root, "prior", "preexisting.go"), "before allocation")
	runGitCmd(t, root, "add", ".")
	runGitCmd(t, root, "commit", "-qm", "preexisting")
	base := intervalHead(t, root)
	writeFile(t, filepath.Join(root, "result.go"), "from this run")
	runGitCmd(t, root, "add", ".")
	runGitCmd(t, root, "commit", "-qm", "run result")
	head := intervalHead(t, root)
	paths, err := CollectIntervalPaths(t.Context(), root, base, head)
	if err != nil || !reflect.DeepEqual(paths, []string{"result.go"}) {
		t.Fatalf("wrong interval: %v %v", paths, err)
	}
	g := &AcceptanceCheckGate{}
	input := AcceptanceInput{Root: root, AcceptanceCriteria: "Update prior/preexisting.go", ResultRef: &executor.WorkspaceResultRef{BaseCommit: base, HeadCommit: head}}
	findings, err := g.Check(t.Context(), input)
	if err != nil || len(findings) != 1 || findings[0].Severity != "CRITICAL" {
		t.Fatalf("pre-allocation work discharged acceptance: %+v %v", findings, err)
	}
	input.Root = t.TempDir()
	if findings, err := g.Check(t.Context(), input); err == nil {
		t.Fatalf("managed Git failure approved: %+v", findings)
	}
	if _, err := BuildIntervalDiffSummary(t.Context(), input.Root, base, head); err == nil {
		t.Fatal("managed summary failure ignored")
	}
	input.Root = root
	input.ResultRef.HeadCommit = strings.Repeat("f", 40)
	if _, err := g.Check(t.Context(), input); err == nil {
		t.Fatal("unreadable managed head fell back to main")
	}
}

func TestManagedAcceptanceEmptyIntervalWithoutFilePaths(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := gitFixture(t)
	base := intervalHead(t, root)
	g := &AcceptanceCheckGate{}
	for _, ac := range []string{"", "Confirm the existing behavior is correct."} {
		t.Run(ac, func(t *testing.T) {
			findings, err := g.Check(t.Context(), AcceptanceInput{Root: root, AcceptanceCriteria: ac, ResultRef: &executor.WorkspaceResultRef{BaseCommit: base, HeadCommit: base}})
			if err != nil {
				t.Fatal(err)
			}
			if len(findings) != 1 || findings[0].Category != "completion_evidence" || findings[0].Severity != "CRITICAL" {
				t.Errorf("direct managed empty interval unexpectedly approved without a declaration: %+v", findings)
			}
		})
	}
	writeFile(t, filepath.Join(root, "result.go"), "package result\n")
	runGitCmd(t, root, "add", ".")
	runGitCmd(t, root, "commit", "-qm", "committed result")
	head := intervalHead(t, root)
	if head == base {
		t.Fatal("fixture did not create a committed interval")
	}
	evaluation, err := g.Evaluate(t.Context(), AcceptanceInput{Root: root, AcceptanceCriteria: "Confirm the existing behavior is correct.", ResultRef: &executor.WorkspaceResultRef{BaseCommit: base, HeadCommit: head}})
	if err != nil || len(evaluation.Findings) != 0 || !evaluation.NoNamedPaths || evaluation.ComparedPaths != 0 || evaluation.Skipped {
		t.Fatalf("expected a nonempty committed interval with no named paths: %+v %v", evaluation, err)
	}
}
