package guidance_test

import (
	"strings"
	"testing"

	guide "wefthq.dev/weft/plugins/weft-local/guidance"
)

func TestClaimGuidanceProgressOrder(t *testing.T) {
	text := guide.ClaimGuidance("task-1", "Task", "agent-1").Guidance
	for _, step := range []string{
		"claimed.", "in_progress", "log your approach at 0%",
		"your claim expires if no progress is logged within 30 minutes.",
		"Continue logging progress as work advances.",
		"For solo work, you complete the task yourself",
	} {
		_, rest, ok := strings.Cut(text, step)
		if !ok {
			t.Fatalf("expected %q next in %q", step, text)
		}
		text = rest
	}
}

// TestClaimGuidanceAcknowledgesSoloCompletion pins the claim response for a
// solo agent. The first-use guide has the claiming agent complete its own
// task, so the claim guidance must say that solo work is completed by the
// agent that did it, while delegated work stays the coordinator's to complete.
func TestClaimGuidanceAcknowledgesSoloCompletion(t *testing.T) {
	for name, text := range map[string]string{
		"claim":    guide.ClaimGuidance("task-1", "Document the project purpose", "first-use-agent").Guidance,
		"revision": guide.RevisionGuidance("task-1", "Document the project purpose").Guidance,
	} {
		t.Run(name, func(t *testing.T) {
			for _, want := range []string{
				"For solo work, you complete the task yourself",
				"after its acceptance criteria pass",
				"For delegated work, completion is not the claimant's to take",
				"report readiness and evidence to the coordinator, who verifies and completes the task",
				"Managed agents return their stage result to the worker",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("%s guidance missing %q:\n%s", name, want, text)
				}
			}
			if strings.Contains(text, "Completion is not the claimant's to take") {
				t.Errorf("%s guidance still states an unconditional ban on claimant completion:\n%s", name, text)
			}
		})
	}
}

func TestCompletionGuidanceWithoutProjectOmitsFollowUp(t *testing.T) {
	g := guide.CompletionGuidance("", "T", "Done", "agent")
	if len(g.RequiredActions) != 0 || g.TotalSteps != 0 || g.NextStepRequired {
		t.Fatalf("unscoped completion offered further work: %+v", g)
	}
}

// TestCompletionGuidanceJoinsSummaryWithoutDoubledPeriod pins the sentence
// join in the completion response: a summary that already ends a sentence
// must not gain a second period.
func TestCompletionGuidanceJoinsSummaryWithoutDoubledPeriod(t *testing.T) {
	cases := map[string]struct{ summary, want string }{
		"trailing period":   {"inspected the file.", "Task 'T' completed: inspected the file. Agent 'a' is now available for new work."},
		"no punctuation":    {"inspected the file", "Task 'T' completed: inspected the file. Agent 'a' is now available for new work."},
		"trailing question": {"is it done?", "Task 'T' completed: is it done? Agent 'a' is now available for new work."},
		"trailing bang":     {"done!", "Task 'T' completed: done! Agent 'a' is now available for new work."},
		"trailing space":    {"inspected the file.  ", "Task 'T' completed: inspected the file. Agent 'a' is now available for new work."},
		"ellipsis kept":     {"partly...", "Task 'T' completed: partly... Agent 'a' is now available for new work."},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := guide.CompletionGuidance("project-1", "T", tc.summary, "a").Guidance
			if got != tc.want {
				t.Errorf("guidance = %q, want %q", got, tc.want)
			}
		})
	}
}
