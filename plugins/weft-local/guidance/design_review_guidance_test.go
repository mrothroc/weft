package guidance_test

import (
	"strings"
	"testing"

	guide "wefthq.dev/weft/plugins/weft-local/guidance"
)

// TestDesignReviewGuidanceRequiresAttest pins the guidance returned with a
// structural design review. The review never approves, so a response that
// carried no guidance (or guidance that stopped at the review) would leave the
// caller at a command that can never grant approval. The guidance must require
// designs attest, carry the review's structural_review_id, name who may supply
// the verdict, and leave the verdict itself a placeholder.
func TestDesignReviewGuidanceRequiresAttest(t *testing.T) {
	const reviewID = "structural-review-1"
	g := guide.DesignReviewGuidance("task-1", reviewID)

	var commands strings.Builder
	for _, step := range g.RequiredActions {
		commands.WriteString(step.Command)
		commands.WriteString(" ")
		commands.WriteString(step.Description)
		commands.WriteString("; ")
	}
	got := commands.String()
	if !strings.Contains(got, "designs action=attest") {
		t.Fatalf("review guidance requires no designs attest step: %s", got)
	}
	if !strings.Contains(got, reviewID) {
		t.Fatalf("review guidance does not carry the review's structural_review_id %q: %s", reviewID, got)
	}
	if !strings.Contains(got, "verdict=<APPROVED|NEEDS_REVISION>") {
		t.Fatalf("review guidance must leave the verdict a placeholder: %s", got)
	}
	for _, want := range []string{"structural", "status_transition", "null", "never approve", "independent", "author", "claimant", "structural_review_id"} {
		if !strings.Contains(g.Guidance, want) {
			t.Errorf("review guidance missing %q: %s", want, g.Guidance)
		}
	}
}
