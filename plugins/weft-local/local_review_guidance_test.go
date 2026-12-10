package weftlocal_test

import (
	"os"
	"strings"
	"testing"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// TestLocalReviewGuidance_WeftLocalDocsNameAttest pins the weft-local docs an
// operator reads before designing. weft-local's bundled `designs review` is a
// STRUCTURAL precondition: it reports status_transition null, never approves,
// and never moves the task. The judged verdict is supplied by the orchestrator —
// an independent reviewer agent (neither the design's author nor the task's
// current claimant) or the human — and recorded with `designs attest` against
// the structural_review_id the review returned. A doc that omits the attest step
// leaves a reader at a review that cannot approve.
func TestLocalReviewGuidance_WeftLocalDocsNameAttest(t *testing.T) {
	embed := func(t *testing.T, path string) string {
		t.Helper()
		body, err := weftlocal.SkillsFS.ReadFile(path)
		if err != nil {
			t.Fatalf("read embedded %s: %v", path, err)
		}
		return string(body)
	}
	skillMD, err := os.ReadFile("skill.md")
	if err != nil {
		t.Fatalf("read skill.md: %v", err)
	}

	for _, tc := range []struct {
		name      string
		body      string
		forbidden []string
	}{
		{
			name: "skill.md",
			body: string(skillMD),
			forbidden: []string{
				"the review gate scores the design and either approves it",
				"designs action=review task_id=\"<id>\"\n```\n\n- **APPROVED**",
			},
		},
		{
			name: "skills/sdlc.md",
			body: embed(t, "skills/sdlc.md"),
			forbidden: []string{
				"If APPROVED → task moves to `ready_for_implementation`",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "skills/sdlc.md" {
				intro, _, _ := strings.Cut(tc.body, "### The Structural Review")
				for _, phrase := range []string{"Use when working with weft-local", "active review provider"} {
					if !strings.Contains(intro, phrase) {
						t.Errorf("skill introduction missing %q", phrase)
					}
				}
				for _, command := range []string{
					`designs action=attest task_id=<id> structural_review_id=<review_id> reviewer_id="<independent_reviewer_id>" reviewer_kind="<agent|human>" verdict="<APPROVED|NEEDS_REVISION>" findings=[{"message": "..."}]`,
					`weft designs attest --task-id <id> --structural-review-id <review_id> --reviewer-id <independent_reviewer_id> --reviewer-kind <agent|human> --verdict <APPROVED|NEEDS_REVISION>`,
				} {
					if !strings.Contains(tc.body, "\n"+command+"\n") {
						t.Errorf("skill lost local example %q", command)
					}
				}
			}
			text := strings.Join(strings.Fields(strings.ToLower(tc.body)), " ")

			// (a) the bundled review is structural only
			for _, term := range []string{"structural", "status_transition", "null"} {
				if !strings.Contains(text, term) {
					t.Errorf("%s does not state the review is structural only (missing %q)", tc.name, term)
				}
			}
			// (b) the orchestrator supplies the judged review
			for _, term := range []string{"independent", "attest", "reviewer"} {
				if !strings.Contains(text, term) {
					t.Errorf("%s does not name the attestation path (missing %q)", tc.name, term)
				}
			}
			// The rule itself, not its two nouns: "author" and "claimant" also
			// appear in unrelated sentences, so single words could not fail.
			if !strings.Contains(text, "not the design's author and not the task's current claimant") {
				t.Errorf("%s does not state that the reviewer is not the design's author and not the task's current claimant", tc.name)
			}
			// (c) both command forms
			for _, term := range []string{"weft designs attest", "--task-id", "--structural-review-id", "--reviewer-id", "--reviewer-kind", "--verdict"} {
				if !strings.Contains(text, term) {
					t.Errorf("%s omits the CLI attest form (missing %q)", tc.name, term)
				}
			}
			for _, term := range []string{"designs action=attest", "task_id=", "structural_review_id=", "reviewer_id=", "reviewer_kind=", "verdict="} {
				if !strings.Contains(text, term) {
					t.Errorf("%s omits the MCP attest form (missing %q)", tc.name, term)
				}
			}
			// (d) another provider supersedes this guidance
			if !strings.Contains(text, "another review provider") {
				t.Errorf("%s does not defer to another review provider", tc.name)
			}
			// (e) reviewer-of-record honesty rules: a verdict must have been
			// obtained, an alias or a kind switch grants no independence, and the
			// local mechanism cannot authenticate reviewer identities.
			for _, term := range []string{"reviewer of record", "not obtained", "does not create independence", "cannot authenticate"} {
				if !strings.Contains(text, term) {
					t.Errorf("%s does not state the reviewer-of-record honesty rules (missing %q)", tc.name, term)
				}
			}
			for _, phrase := range tc.forbidden {
				if strings.Contains(text, strings.Join(strings.Fields(strings.ToLower(phrase)), " ")) {
					t.Errorf("%s still contains the retired claim %q", tc.name, phrase)
				}
			}
		})
	}
}
