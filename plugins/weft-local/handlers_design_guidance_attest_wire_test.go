package weftlocal

import (
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

// TestDesignStoreGuidanceNamesAttestWire pins the runtime guidance a caller
// receives with the designs store/create response. weft-local's bundled review
// is a structural precondition that never approves, so guidance that stops at
// "submit it for review" leaves the caller at a command that cannot grant
// approval. The response must instead require designs attest and name the
// independent-reviewer rule.
func TestDesignStoreGuidanceNamesAttestWire(t *testing.T) {
	p := newLiveGuidancePlugin(t)
	project := liveProjectID(t, p)

	for _, action := range []string{"create", "store"} {
		t.Run(action, func(t *testing.T) {
			taskID := liveTaskID(t, p, project, "", "attested design guidance", true)
			liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": taskID, "agent_id": "design-author"})
			raw := liveCall(t, p, "designs", testfixture.DesignInput(map[string]any{"action": action, "task_id": taskID, "agent_id": "design-author"}, "<problem_analysis>p</problem_analysis><proposed_solution>s</proposed_solution><implementation_plan>i</implementation_plan><technical_decisions>t</technical_decisions><testing_strategy>test</testing_strategy><risk_assessment>risk</risk_assessment>"))

			g := livePatternGuidance(t, raw)
			foundAttest := false
			for _, step := range g.RequiredActions {
				if strings.HasPrefix(step.Command, "designs action=attest") {
					foundAttest = true
				}
			}
			if !foundAttest {
				t.Errorf("%s guidance requires no designs attest step: %+v", action, g.RequiredActions)
			}
			for _, want := range []string{"structural", "status_transition", "null", "independent", "author", "claimant", "structural_review_id"} {
				if !strings.Contains(g.Guidance, want) {
					t.Errorf("%s guidance missing %q: %s", action, want, g.Guidance)
				}
			}
			if !strings.Contains(g.Guidance, "never approve") {
				t.Errorf("%s guidance does not say the structural review never approves: %s", action, g.Guidance)
			}
		})
	}
}
