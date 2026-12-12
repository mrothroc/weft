package weftsdlc

import (
	"strings"
	"testing"
)

// TestKBEscalation_ReceiptReadbackAnchors pins the receipt-first recipe in the
// KB Escalation section of every shared burndown/verification skill.
//
// Search can lag a write. Pin readback by the answer receipt so a stale
// search cannot be mistaken for a reason to file another request.
//
// The assertions are scoped to the "## KB Escalation" section on purpose: the
// recipe being present anywhere else in the file does not help an agent who is
// reading the escalation procedure. Section extraction failure is a Fatalf, so a
// renamed heading can never let these subtests pass vacuously.
func TestKBEscalation_ReceiptReadbackAnchors(t *testing.T) {
	// One anchor per recipe clause. Anchors are short literals taken from the
	// shipped wording; no synonym lists (ADR 0017: an armed synonym list catches
	// paraphrases it was not written for and flags correct prohibitions).
	anchors := []struct {
		name   string
		phrase string
		why    string
	}{
		{"answer-receipt", "answer.knowledge_decision_id", "read the KB identifier from the human answer"},
		{"readback-command", "knowledge action=get decision_id=", "the recipe must name the authoritative read surface"},
		{"cite-returned-id", "results[0]", "the first ranked search hit is not the decision that was recorded"},
		{"never-repeat-request", "repeat a request because a later search came back empty", "a permanent write must not be repeated on projection lag"},
		{"reconcile-before-retry", "must be reconciled before any retry", "an ambiguous or timed-out request needs the write reconciled first"},
		{"count-is-not-identity", "not proof the record is yours", "a rising search count under concurrent writers is not identity proof"},
	}

	for _, skill := range operatorDecisionSkills {
		t.Run(skill, func(t *testing.T) {
			body, err := SkillsFS.ReadFile("skills/" + skill + ".md")
			if err != nil {
				t.Fatalf("read embedded skill %s: %v", skill, err)
			}
			section, ok := kbEscalationSection(string(body))
			if !ok {
				t.Fatalf("%s.md has no %q heading", skill, kbEscalationHeading)
			}
			if strings.TrimSpace(strings.TrimPrefix(section, kbEscalationHeading)) == "" {
				t.Fatalf("%s.md has an empty %q section", skill, kbEscalationHeading)
			}
			// forbiddenPhraseAppears collapses the PATTERN only; the body must be
			// collapsed by the caller (the convention skill_content_test.go uses).
			collapsed := collapseForPhraseMatch(section)
			for _, a := range anchors {
				if !forbiddenPhraseAppears(collapsed, a.phrase) {
					t.Errorf("%s.md %q section is missing the %q anchor (%s)", skill, kbEscalationHeading, a.phrase, a.why)
				}
			}
		})
	}
}

const kbEscalationHeading = "## KB Escalation"

// kbEscalationSection returns the body of the "## KB Escalation" section.
func kbEscalationSection(body string) (string, bool) {
	return sectionByHeading(body, kbEscalationHeading)
}

// sectionByHeading returns the section whose heading line equals heading
// (trailing whitespace ignored): the heading line through the line before the
// next "## " heading. ok is false when the heading is absent. Shared by the KB
// receipt guard and the deploy-ceremony checklist guard so the two cannot drift
// on how a section boundary is found.
func sectionByHeading(body, heading string) (string, bool) {
	lines := strings.Split(body, "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimRight(line, " \t") == heading {
			start = i
			break
		}
	}
	if start < 0 {
		return "", false
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "## ") {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n"), true
}

var operatorDecisionSkills = []string{
	"agent-dispatch-burndown", "code-review-burndown", "coordinator-task-discipline",
	"deploy-ceremony", "deploy-verification", "plan-breakdown",
	"plan-review-burndown", "test-verification-burndown",
}

// TestOperatorDecisionsRequest pins the instruction in the escalation procedure.
func TestOperatorDecisionsRequest(t *testing.T) {
	for _, skill := range operatorDecisionSkills {
		body, err := SkillsFS.ReadFile("skills/" + skill + ".md")
		if err != nil {
			t.Fatal(err)
		}
		section, _ := kbEscalationSection(string(body))
		if !strings.Contains(collapseForPhraseMatch(section), "weft decisions request") {
			t.Errorf("%s missing weft decisions request in %s", skill, kbEscalationHeading)
		}
	}
}
