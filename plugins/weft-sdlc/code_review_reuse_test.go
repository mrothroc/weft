package weftsdlc

import (
	"strings"
	"testing"
)

// budgetAnchors pins the operator's review budget wording (KB a6dde6fe): one
// automated review plus at most one independent read, explicit blocking
// criteria, recorded dispositions for everything else, and a stop rule. It is
// shared by the code-review and plan-review guards so both skills carry the
// same instruction. These are literal-phrase guards (ADR 0017): they pin
// wordings, not meanings.
var budgetAnchors = []struct {
	phrase string
	why    string
}{
	{"one automated weft review", "the budget allows exactly one automated review per change"},
	{"at most one independent read", "independent reading is capped at one, not a second review loop"},
	{"named test", "a deferred finding must name the test that will prove it"},
	{"scope decision", "blocking findings left after the budget go to the operator as a scope decision"},
	{"NEEDS_REVISION", "a complete deploy review may qualify for audited deferrals"},
	{"audited deferrals", "eligible deploy findings use the operator's documented transition"},
}

// budgetForbidden pins the retired instruction to iterate to zero findings; it
// must not return. Shared so a deletion from one skill's guard is visible in
// the other.
var budgetForbidden = []struct {
	phrase string
	why    string
}{
	{"even suggestions", "the retired rule demanded a fix for suggestions too"},
	{"zero valid findings", "the retired rule required iterating until the review reported nothing valid"},
}

// TestCodeReviewBurndown_ReusesOriginalScopeAndGuidance pins the re-review
// contract in code-review-burndown.md: a re-review calls the review tool with
// the ORIGINAL call's inputs, unchanged, and the loop ends on the review budget
// rather than on zero findings.
//
// WHY: operator records report that re-review calls carrying guidance
// narrating "what changed since the last review" — or asserting nothing had
// changed — drew APPROVED verdicts in 20-36 seconds (a reported incident,
// not a reproduced experiment). The guidance had become
// the evidence being judged, so a reviewer-facing claim of "fixed" substituted
// for the reviewer finding it. The fix is to keep the review's inputs stable:
// same file set, same substantive guidance, byte-for-byte, so the reviewer
// judges the current tree the same way it judged the first one. Dispositions
// (fixed with a commit/ref, refuted with evidence, deferred with a task) move
// to a ledger the guidance never sees.
//
// This is a wording guard on the skill's own text (it asserts nothing about
// what the review tool enforces), and it is literal, so a paraphrase that still
// steered the reviewer would pass. The reach is stated here, not overstated.
func TestCodeReviewBurndown_ReusesOriginalScopeAndGuidance(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/code-review-burndown.md")
	if err != nil {
		t.Fatalf("read embedded code review burndown skill: %v", err)
	}
	text := string(body)

	const heading = "## Re-review Within the Budget"
	section, ok := sectionByHeading(text, heading)
	if !ok {
		t.Fatalf("code-review-burndown.md has no %q heading", heading)
	}
	if strings.TrimSpace(strings.TrimPrefix(section, heading)) == "" {
		t.Fatalf("code-review-burndown.md has an empty %q section", heading)
	}
	// forbiddenPhraseAppears collapses the PATTERN only; collapse the body too,
	// or every anchor that crosses a wrap is a permanently dead assertion.
	collapsed := collapseForPhraseMatch(section)

	required := []struct {
		phrase string
		why    string
	}{
		{"<original files>", "the re-review template must pass the original file set"},
		{"<original guidance, unchanged>", "the re-review template must pass the original guidance unchanged"},
		{"byte-for-byte", "reuse must be exact, not a paraphrase of the original inputs"},
		{"original set plus that file", "a newly added file extends the original set; it never narrows it"},
		{"separate ledger", "finding dispositions live in their own ledger"},
		{"disposition outside the guidance", "the ledger is outside the guidance the reviewer reads"},
		{"never put \"what changed\"", "change narratives must not enter the guidance"},
	}
	required = append(required, budgetAnchors...)
	for _, a := range required {
		if !forbiddenPhraseAppears(collapsed, a.phrase) {
			t.Errorf("code-review-burndown.md %q is missing the %q anchor (%s)", heading, a.phrase, a.why)
		}
	}

	forbidden := []struct {
		phrase string
		why    string
	}{
		{"what changed since last review", "guidance narrating the caller's changes biases the reviewer toward approving them"},
		{"<same-or-updated files>", "an open-ended file set lets a re-review silently narrow the original scope"},
	}
	forbidden = append(forbidden, budgetForbidden...)
	for _, f := range forbidden {
		if forbiddenPhraseAppears(collapsed, f.phrase) {
			t.Errorf("code-review-burndown.md %q still contains the forbidden phrase %q (%s)", heading, f.phrase, f.why)
		}
	}
}

// TestPlanReviewBurndown_ReviewWithinBudget pins the same operator review
// budget in plan-review-burndown.md's re-review section: the plan review runs
// once plus at most one independent read, only blocking findings block, every
// other finding gets a recorded disposition, and the force=true bypass stays
// refused. The re-run command is kept because a fix batch is still the one
// re-review the budget allows. Literal-phrase guard (ADR 0017).
func TestPlanReviewBurndown_ReviewWithinBudget(t *testing.T) {
	text := readSkill(t, "plan-review-burndown")

	const heading = "## Review Within the Budget"
	section, ok := sectionByHeading(text, heading)
	if !ok {
		t.Fatalf("plan-review-burndown.md has no %q heading", heading)
	}
	if strings.TrimSpace(strings.TrimPrefix(section, heading)) == "" {
		t.Fatalf("plan-review-burndown.md has an empty %q section", heading)
	}
	collapsed := collapseForPhraseMatch(section)

	required := []struct {
		phrase string
		why    string
	}{
		{"releases action=review id=\"<release_id>\"", "the re-run command is retained"},
		{"force=true", "the force bypass stays refused"},
	}
	required = append(required, budgetAnchors...)
	for _, a := range required {
		if !forbiddenPhraseAppears(collapsed, a.phrase) {
			t.Errorf("plan-review-burndown.md %q is missing the %q anchor (%s)", heading, a.phrase, a.why)
		}
	}

	for _, f := range budgetForbidden {
		if forbiddenPhraseAppears(collapsed, f.phrase) {
			t.Errorf("plan-review-burndown.md %q still contains the forbidden phrase %q (%s)", heading, f.phrase, f.why)
		}
	}
}
