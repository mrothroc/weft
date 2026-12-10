package main

import (
	"strings"
	"testing"
)

func TestTargetVerdictRejectsFalseProofs(t *testing.T) {
	for _, arm := range []struct {
		name, log string
		rc        int
	}{
		{"wired to true", "", 0},
		{"unrelated failure", "could not evaluate generation", 2},
		{"wrong path", "WORKTREE_GENERATED_MISMATCH other.md", 2},
		{"wrong comparison", "COMMITTED_GENERATED_DRIFT artifact.txt", 2},
	} {
		t.Run(arm.name, func(t *testing.T) {
			err := targetVerdict(arm.rc, arm.log, "WORKTREE_GENERATED_MISMATCH", "artifact.txt", "COMMITTED_GENERATED_DRIFT")
			if err == nil {
				t.Fatal("false refusal proof accepted")
			}
		})
	}
	if err := targetVerdict(2, "WORKTREE_GENERATED_MISMATCH \"artifact.txt\"", "WORKTREE_GENERATED_MISMATCH", "artifact.txt", "COMMITTED_GENERATED_DRIFT"); err != nil {
		t.Fatal(err)
	}
	if err := targetVerdict(0, "verify-generated: OK (1 selected pathspecs)", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := targetVerdict(2, "ERROR", "", "", ""); err == nil || !strings.Contains(err.Error(), "clean") {
		t.Fatalf("positive control failed: %v", err)
	}
}

func TestCombinedTargetProofRequiresEachNamedPath(t *testing.T) {
	arms := []targetArm{
		{name: "edited-artifact", expectedPath: "artifact.md", need: "WORKTREE_GENERATED_MISMATCH", forbid: "COMMITTED_GENERATED_DRIFT"},
		{name: "registered-region", expectedPath: "region.md", need: "WORKTREE_GENERATED_MISMATCH", forbid: "COMMITTED_GENERATED_DRIFT"},
	}
	partial := "WORKTREE_GENERATED_MISMATCH\n  \"artifact.md\"\n"
	if err := targetGroupVerdict(2, partial, arms); err == nil || !strings.Contains(err.Error(), "registered-region") {
		t.Fatalf("an unrelated artifact refusal masked missing region coverage: %v", err)
	}
	if err := targetGroupVerdict(2, partial+"  \"region.md\"\n", arms); err != nil {
		t.Fatal(err)
	}
	if err := targetGroupVerdict(0, partial+"  \"region.md\"\n", arms); err == nil {
		t.Fatal("successful target was accepted as refusal evidence")
	}
}
