package weftsdlc

import (
	"regexp"
	"strings"
	"testing"
)

func TestAgentDispatchBurndownUsesProviderReviewGuidance(t *testing.T) {
	raw, err := SkillsFS.ReadFile("skills/agent-dispatch-burndown.md")
	if err != nil {
		t.Fatal(err)
	}
	body := collapseForPhraseMatch(string(raw))
	local := regexp.MustCompile(`\bdesigns\s+(?:action\s*=\s*)?attest\b|\bstructural_review_id\b`)
	if match := local.FindString(body); match != "" {
		t.Errorf("shared dispatch prompt includes local instruction %q", match)
	}
	if forbiddenPhraseAppears(body, "the review gate scores the design and either approves it") {
		t.Error("shared dispatch prompt contains the retired claim that the bundled review approves")
	}
	for _, phrase := range []string{"active review provider", "weft-local:design-attestation", "independent approval"} {
		if !requiredPhraseAppears(body, phrase) {
			t.Errorf("shared dispatch prompt missing %q", phrase)
		}
	}
}

// requiredPhraseAppears reports whether collapsedBody carries term. Both sides
// are collapsed (lower-cased, whitespace-folded) so a term written with a
// capital or hard-wrapped inside the skill still matches; comparing a
// mixed-case or wrapped term against the collapsed body raw would fail for the
// wrong reason. Mirrors forbiddenPhraseAppears.
func requiredPhraseAppears(collapsedBody, term string) bool {
	return strings.Contains(collapsedBody, collapseForPhraseMatch(term))
}

// TestLocalReviewGuidance_SkillsNameAttest pins first-use's weft-local guidance.
// The bundled `designs review` is a
// STRUCTURAL check: it reports status_transition null and never approves. The
// judged verdict is the orchestrator's to obtain — from an independent reviewer
// agent (neither the design's author nor the task's current claimant) or the
// human — and to record with `designs attest`. A skill that still tells a reader
// the review approves, without the attest step, sends the reader to a command
// that cannot grant approval.
func TestLocalReviewGuidance_SkillsNameAttest(t *testing.T) {
	for _, tc := range []struct {
		name      string
		file      string
		forbidden []string
	}{
		{
			name: "first-use",
			file: "skills/first-use.md",
			forbidden: []string{
				// The retired claim that the bundled review approves.
				"The review gate scores the design and either approves it",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := SkillsFS.ReadFile(tc.file)
			if err != nil {
				t.Fatalf("read embedded skill %s: %v", tc.file, err)
			}
			text := collapseForPhraseMatch(string(body))

			// (a) the structural-only statement
			for _, term := range []string{"structural", "status_transition", "null"} {
				if !requiredPhraseAppears(text, term) {
					t.Errorf("%s does not state the review is structural only (missing %q)", tc.file, term)
				}
			}
			// the orchestrator supplies the judged review
			for _, term := range []string{"independent", "attest", "reviewer"} {
				if !requiredPhraseAppears(text, term) {
					t.Errorf("%s does not name the attestation path (missing %q)", tc.file, term)
				}
			}
			// The rule itself, not its two nouns: "author" and "claimant" also
			// appear in unrelated sentences, so single words could not fail.
			if !requiredPhraseAppears(text, "neither the design's author nor the task's current claimant") {
				t.Errorf("%s does not state that the reviewer is neither the design's author nor the task's current claimant", tc.file)
			}
			// (c) both command forms
			for _, term := range []string{"weft designs attest", "--task-id", "--structural-review-id", "--reviewer-id", "--reviewer-kind", "--verdict"} {
				if !requiredPhraseAppears(text, term) {
					t.Errorf("%s omits the CLI attest form (missing %q)", tc.file, term)
				}
			}
			for _, term := range []string{"designs action=attest", "task_id=", "structural_review_id=", "reviewer_id=", "reviewer_kind=", "verdict="} {
				if !requiredPhraseAppears(text, term) {
					t.Errorf("%s omits the MCP attest form (missing %q)", tc.file, term)
				}
			}
			// (d) another provider supersedes this guidance
			if !requiredPhraseAppears(text, "another review provider") {
				t.Errorf("%s does not defer to another review provider", tc.file)
			}
			// (e) reviewer-of-record honesty rules
			for _, term := range []string{"reviewer of record", "not obtained", "does not create independence", "cannot authenticate"} {
				if !requiredPhraseAppears(text, term) {
					t.Errorf("%s does not state the reviewer-of-record honesty rules (missing %q)", tc.file, term)
				}
			}
			for _, phrase := range tc.forbidden {
				if forbiddenPhraseAppears(text, phrase) {
					t.Errorf("%s still contains the retired claim %q", tc.file, phrase)
				}
			}
		})
	}
}
