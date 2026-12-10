package acceptance

import (
	"context"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestReviewAcceptanceEmptyCommitIsEmptyPatch(t *testing.T) {
	root := gitFixture(t)
	base := intervalHead(t, root)
	runGitCmd(t, root, "commit", "--allow-empty", "-m", "empty")
	head := intervalHead(t, root)
	if head == base {
		t.Fatal("fixture did not advance HEAD")
	}

	g := &AcceptanceCheckGate{}
	findings, err := g.Check(context.Background(), AcceptanceInput{
		Root:      root,
		ResultRef: &executor.WorkspaceResultRef{BaseCommit: base, HeadCommit: head},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) != 1 || findings[0].Category != "completion_evidence" || !strings.Contains(findings[0].Message, "empty patch") {
		t.Fatalf("allow-empty commit interval approved: %+v", findings)
	}
}
