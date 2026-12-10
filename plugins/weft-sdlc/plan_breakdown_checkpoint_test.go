package weftsdlc

import (
	"strings"
	"testing"
)

// TestPlanBreakdown_PreCreateCheckpointAndHandoff and the two sibling tests
// pin the planning contract that observed breakdown windows were missing.
//
// WHY: transcript mining found the contract topics read before the first
// entity create in 0 of 6 observed breakdown windows, and an exact-label
// release lookup before the first create also in 0 of 6. The gate and review
// surfaces read a plan the agent had already built, so a breakdown that skipped
// its contract reads or guessed at the release was only caught downstream — or
// not at all. The checkpoint makes those two reads an explicit precondition of
// the first create, and the handoff makes a non-APPROVED review an explicit
// stop rather than a sentence the agent may read as optional.
//
// The 0/6 figures are a proxy measured from invocation windows and may
// over-flag (a read outside the window is not counted); they motivate the
// wording, they are not a claim about any particular breakdown. These are
// literal wording guards: they assert presence in the skill text and say
// nothing about what any runtime enforces.
func TestPlanBreakdown_PreCreateCheckpoint(t *testing.T) {
	text := readSkill(t, "plan-breakdown")

	const heading = "## Pre-Create Checkpoint"
	section, ok := sectionByHeading(text, heading)
	if !ok {
		t.Fatalf("plan-breakdown.md has no %q heading", heading)
	}
	if strings.TrimSpace(strings.TrimPrefix(section, heading)) == "" {
		t.Fatalf("plan-breakdown.md has an empty %q section", heading)
	}

	// The checkpoint is only a precondition if it sits before the step it
	// gates, so the ordering is asserted on byte offsets, not just presence.
	checkpointAt := strings.Index(text, heading)
	hierarchyAt := strings.Index(text, "## Build The Right Hierarchy")
	if hierarchyAt < 0 {
		t.Fatalf("plan-breakdown.md has no %q heading", "## Build The Right Hierarchy")
	}
	if checkpointAt > hierarchyAt {
		t.Errorf("plan-breakdown.md: %q must come before %q (offsets %d vs %d)",
			heading, "## Build The Right Hierarchy", checkpointAt, hierarchyAt)
	}

	// forbiddenPhraseAppears collapses the PATTERN only; collapse the body too,
	// or every anchor that crosses a wrap is a permanently dead assertion.
	collapsed := collapseForPhraseMatch(section)
	required := []struct {
		phrase string
		why    string
	}{
		{"before the first release, epic, journey, or task create", "the checkpoint gates the first create of any entity kind"},
		{"whether the read succeeded", "each contract read is recorded with its outcome"},
		{"a failed or empty read is not a read", "an unread contract topic must not count as read"},
		{"no release carries this label; creating one", "the label lookup result is recorded explicitly, including absence"},
		{"if either is missing, do not create anything", "both preconditions are required before any create"},
		{"from this same breakdown", "a resumed checkpoint must be this breakdown's own evidence"},
	}
	for _, a := range required {
		if !forbiddenPhraseAppears(collapsed, a.phrase) {
			t.Errorf("plan-breakdown.md %q is missing the %q anchor (%s)", heading, a.phrase, a.why)
		}
	}
}

func TestPlanBreakdown_ReviewHandoffToBurndown(t *testing.T) {
	text := readSkill(t, "plan-breakdown")

	const heading = "## Review Before Dispatch"
	section, ok := sectionByHeading(text, heading)
	if !ok {
		t.Fatalf("plan-breakdown.md has no %q heading", heading)
	}
	if strings.TrimSpace(strings.TrimPrefix(section, heading)) == "" {
		t.Fatalf("plan-breakdown.md has an empty %q section", heading)
	}
	collapsed := collapseForPhraseMatch(section)
	required := []struct {
		phrase string
		why    string
	}{
		{"hand off to the `plan-review-burndown` skill", "the handoff must name the skill that owns the loop"},
		{"release id and the review result", "the handoff must carry the release and the outcome it hands off"},
		{"the disposition and the review session id", "the handed-off result must name the outcome and identify the review attempt"},
	}
	for _, a := range required {
		if !forbiddenPhraseAppears(collapsed, a.phrase) {
			t.Errorf("plan-breakdown.md %q is missing the %q anchor (%s)", heading, a.phrase, a.why)
		}
	}
}

// TestPlanReviewBurndown_RecordsVerdictOrNoVerdict pins the recorded-evidence
// rule: transport failure and verdict must be distinguishable in whatever the
// agent writes down. The skill already said a transport failure is safe to
// retry; what was missing was the bookkeeping, so a no-verdict attempt could
// be reported as a verdict and a real verdict could be re-rolled as if it had
// never been produced.
func TestPlanReviewBurndown_RecordsVerdictOrNoVerdict(t *testing.T) {
	text := readSkill(t, "plan-review-burndown")

	const heading = "## ESCALATE Is Terminal"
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
		{"record every review attempt with its outcome class", "each attempt is recorded, classified"},
		{"never recorded or reported as a verdict", "a transport failure must not be written down as an outcome"},
		{"does not count as a review", "a no-verdict attempt supplies no review evidence"},
		{"never retried as if it were transport", "a recorded verdict must not be re-rolled"},
	}
	for _, a := range required {
		if !forbiddenPhraseAppears(collapsed, a.phrase) {
			t.Errorf("plan-review-burndown.md %q is missing the %q anchor (%s)", heading, a.phrase, a.why)
		}
	}
}

// readSkill returns the embedded skill body, failing the test on a read error
// so each guard does not repeat the same three-line preamble.
func readSkill(t *testing.T, name string) string {
	t.Helper()
	body, err := SkillsFS.ReadFile("skills/" + name + ".md")
	if err != nil {
		t.Fatalf("read embedded skill %s: %v", name, err)
	}
	return string(body)
}
