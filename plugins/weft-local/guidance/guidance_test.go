package guidance_test

import (
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp"
	guide "wefthq.dev/weft/plugins/weft-local/guidance"
)

// TestReleaseCreateGuidance_RequiredActionsPreserved pins the release-create
// path's required lifecycle actions. Project-create guidance treats release
// planning as optional; release-linked work must keep its real requirements.
func TestReleaseCreateGuidance_RequiredActionsPreserved(t *testing.T) {
	g := guide.ReleaseCreateGuidance("rel-1", "First Release", "planned", nil)

	if !g.NextStepRequired {
		t.Error("release create guidance must still require a next step")
	}
	want := []mcp.ActionStep{
		mcp.Step("", "Create and assign tasks to this release"),
		mcp.Step("releases action=review id=rel-1", "Run plan review — fix blockers and record a disposition for every other finding; stop at the review budget"),
		mcp.Step(`knowledge action=search project_id="<project_id>" query="<ambiguity>"`, "If a finding needs human input, check KB first, then present 3 options"),
		mcp.Step("releases action=update id=rel-1 status=in_progress", "Transition to in_progress when plan review passes"),
	}
	if !reflect.DeepEqual(g.RequiredActions, want) {
		t.Errorf("release create RequiredActions changed\n got: %#v\nwant: %#v", g.RequiredActions, want)
	}
	if !strings.Contains(g.Guidance, "plan review") {
		t.Errorf("release create guidance lost its plan-review precondition: %q", g.Guidance)
	}
}

// guidanceText flattens a PatternGuidance into every string an agent receives:
// its Guidance plus every RequiredAction's command and description.
func guidanceText(g mcp.PatternGuidance) string {
	var b strings.Builder
	b.WriteString(g.Guidance)
	for _, a := range g.RequiredActions {
		b.WriteString("\n")
		b.WriteString(a.Command)
		b.WriteString(" ")
		b.WriteString(a.Description)
	}
	return b.String()
}

// TestGuidanceTeachesReviewBudgetNotIterationToZero pins the review budget on
// every flow that carries a review instruction. Iterating a review to zero
// findings is the gold-plating failure the budget forbids: one automated review
// plus at most one independent read, fix the blockers, record a disposition for
// the rest, then stop and take a scope decision if a blocker remains. The
// budget-carrying flows must say so; no guidance flow may tell an agent to keep
// iterating until nothing is reported.
func TestGuidanceTeachesReviewBudgetNotIterationToZero(t *testing.T) {
	// iterateToZero is phrasing that tells an agent to keep reviewing until no
	// findings remain. The budget forbids it.
	iterateToZero := []string{
		"until clean",
		"even suggestions",
		"including suggestions",
		"no valid findings",
		"nothing valid",
		"until zero",
	}
	// budgetTerms are the load-bearing parts of the budget rule a
	// budget-carrying flow must state.
	budgetTerms := []string{
		"review budget",
		"blockers",
		"record a disposition",
		"backlog task with a named test",
		"scope decision",
	}

	flows := []struct {
		name       string
		g          mcp.PatternGuidance
		wantBudget bool
	}{
		{"release planned (status)", guide.ReleaseStatusGuidance("rel-1", "Budget", "planned"), true},
		{"release planned (create)", guide.ReleaseCreateGuidance("rel-1", "Budget", "planned", nil), true},
		{"release deployed (status)", guide.ReleaseStatusGuidance("rel-1", "Budget", "deployed"), true},
		{"release ready for review", guide.ReleaseReadyForReviewGuidance("rel-1", "Budget"), false},
		{"release in progress (status)", guide.ReleaseStatusGuidance("rel-1", "Budget", "in_progress"), false},
		{"release cancelled (status)", guide.ReleaseStatusGuidance("rel-1", "Budget", "cancelled"), false},
	}

	for _, f := range flows {
		t.Run(f.name, func(t *testing.T) {
			text := guidanceText(f.g)
			lower := strings.ToLower(text)
			for _, phrase := range iterateToZero {
				if strings.Contains(lower, phrase) {
					t.Errorf("%s still tells an agent to iterate until zero findings (matched %q):\n%s", f.name, phrase, text)
				}
			}
			if !f.wantBudget {
				return
			}
			for _, term := range budgetTerms {
				if !strings.Contains(lower, term) {
					t.Errorf("%s does not state the review budget (missing %q):\n%s", f.name, term, text)
				}
			}
		})
	}
}

// TestReleaseStatusGuidance_AllStatuses verifies guidance is produced for every
// SDLC release status and falls back gracefully for unrecognized statuses.
func TestReleaseStatusGuidance_AllStatuses(t *testing.T) {
	for _, status := range []string{"planned", "in_progress", "deployed", "cancelled"} {
		g := guide.ReleaseStatusGuidance("rel-1", "Status Test", status)
		if g.Guidance == "" {
			t.Errorf("status %q produced empty guidance", status)
		}
		if len(g.RequiredActions) == 0 {
			t.Errorf("status %q produced no required actions", status)
		}
	}

	archived := guide.ReleaseStatusGuidance("rel-1", "Status Test", "archived")
	if archived.Guidance != "Release 'Status Test' is archived and no longer active." ||
		archived.NextStepRequired || len(archived.RequiredActions) != 0 {
		t.Errorf("archived release guidance = %+v, want inactive status and no actions", archived)
	}
	created := guide.ReleaseCreateGuidance("rel-1", "Status Test", "archived", nil)
	if created.Guidance != archived.Guidance {
		t.Errorf("archived create guidance = %q, want %q", created.Guidance, archived.Guidance)
	}

	// Unrecognized status must not panic and must still return a non-empty
	// neutral message.
	g := guide.ReleaseStatusGuidance("rel-1", "Status Test", "some_unknown_status")
	if g.Guidance == "" {
		t.Error("unrecognized status produced empty guidance")
	}
}
