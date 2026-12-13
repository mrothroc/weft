package weftlocal

import (
	"strings"
	"testing"
)

// TestTaskLifecycleClaimGuidanceWire pins what a claimant is told to do after a
// successful claim. For delegated work the claimant reports
// readiness and evidence to the coordinator, who verifies and completes the task.
// A `tasks action=complete` step in the claim guidance tells the claimant the
// opposite, so this test refuses one.
func TestTaskLifecycleClaimGuidanceWire(t *testing.T) {
	for _, tc := range []struct {
		name        string
		needsDesign bool
	}{
		{name: "todo"},
		{name: "needs_design", needsDesign: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newLiveGuidancePlugin(t)
			project := liveProjectID(t, p)
			id := liveTaskID(t, p, project, "", "claim guidance", tc.needsDesign)
			raw := liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": id, "agent_id": "executor"})

			response := lifecycleResponseObject(t, raw)
			if object := lifecycleResponseObject(t, response["pattern_guidance"]); object["required_actions"] == nil {
				t.Fatal("claim response displaced pattern_guidance.required_actions")
			}

			g := livePatternGuidance(t, raw)
			if len(g.RequiredActions) == 0 {
				t.Fatal("claim guidance requires no action at all")
			}
			if !tc.needsDesign {
				if len(g.RequiredActions) != 3 || g.TotalSteps != 3 ||
					g.RequiredActions[0].Command != "tasks action=update task_id="+id+" status=in_progress" ||
					!strings.HasPrefix(g.RequiredActions[1].Command, "tasks action=log_progress task_id="+id+" agent_id=executor percentage=0 notes=") ||
					!strings.Contains(g.RequiredActions[2].Command, "percentage=<progress>") {
					t.Errorf("want in_progress, initial approach and ongoing progress, got %+v", g)
				}
			}
			for _, action := range g.RequiredActions {
				parts := strings.Fields(action.Command)
				if len(parts) > 0 && parts[0] == "tasks" {
					for _, part := range parts[1:] {
						if part == "action=complete" {
							t.Errorf("claim guidance requires complete: %s", action.Command)
						}
					}
				}
			}
			for _, forbidden := range []string{"tasks action=complete", "mark the task complete", "mark task complete", "ready to complete"} {
				if strings.Contains(strings.ToLower(g.Guidance), forbidden) {
					t.Errorf("claim guidance tells the claimant to complete (%q): %s", forbidden, g.Guidance)
				}
			}
			if !strings.Contains(g.Guidance, "coordinator") {
				t.Errorf("claim guidance does not name the coordinator as owner of completion: %s", g.Guidance)
			}
		})
	}
}
