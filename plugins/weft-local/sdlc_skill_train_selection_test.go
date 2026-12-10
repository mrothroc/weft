package weftlocal

import (
	"strings"
	"testing"
)

// TestSDLCWorkflowSkill_PointsAtTrainSelectionGuidance pins the pointer added
// to the weft-sdlc-workflow skill (skills/sdlc.md). That skill's release
// planning list creates a release carrying a `train:` label but gave the
// reader no way to CHOOSE the train, so a new label was the default. The
// selection guidance lives in the release-planning topic; the skill must
// point at it rather than restate it.
//
// The prose is hard-wrapped, so both sides are lower-cased and whitespace-
// folded before matching; a phrase assertion sensitive to where the wrap
// lands would fail for the wrong reason.
func TestSDLCWorkflowSkill_PointsAtTrainSelectionGuidance(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/sdlc.md")
	if err != nil {
		t.Fatalf("read embedded skills/sdlc.md: %v", err)
	}
	text := collapseWhitespace(strings.ToLower(string(body)))
	required := []struct {
		phrase string
		why    string
	}{
		{"release-planning", "the skill must name the topic that owns the guidance"},
		{"release trains", "the pointer must name the section holding the guidance"},
		{"existing", "the pointer must say to look for an existing train"},
		{"ask the operator", "the pointer must carry the ambiguity escalation"},
	}
	for _, r := range required {
		if !strings.Contains(text, collapseWhitespace(strings.ToLower(r.phrase))) {
			t.Errorf("skills/sdlc.md missing train-selection pointer %q: %s", r.phrase, r.why)
		}
	}
}
