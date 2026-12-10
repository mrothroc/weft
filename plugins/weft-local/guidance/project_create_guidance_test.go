package guidance_test

// Contract test for ProjectCreateGuidance.
//
// A brand-new project must NOT present release or epic planning as required: the
// smallest useful next step is a single project-only task with acceptance
// criteria. Release/epic planning stays discoverable as optional guidance text.
//
// The negative control reconstructs the earlier mandatory-planning response
// verbatim and proves the validator REJECTS it, so the assertion cannot
// silently pass on that behaviour.

import (
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/guidance"
)

// projectCreateGuidanceViolations returns the list of contract violations in a
// project-create guidance value. An empty list means the value satisfies the
// fixed contract: no required next step, exactly one required action (a
// project-only task create), no epic/release command among the required
// actions, and optional planning named in the guidance text.
func projectCreateGuidanceViolations(g mcp.PatternGuidance) []string {
	var violations []string
	if g.NextStepRequired {
		violations = append(violations, "next_step_required must be false for a new project")
	}
	if len(g.RequiredActions) != 1 {
		violations = append(violations, "must have exactly one required action (a project-only task create)")
	}
	for _, a := range g.RequiredActions {
		if strings.Contains(a.Command, "epics action=") {
			violations = append(violations, "required action must not create an epic: "+a.Command)
		}
		if strings.Contains(a.Command, "releases action=") {
			violations = append(violations, "required action must not create a release: "+a.Command)
		}
	}
	if !strings.Contains(strings.ToLower(g.Guidance), "optional") {
		violations = append(violations, "guidance must name release/epic planning as optional")
	}
	return violations
}

// legacyProjectCreateGuidance is the earlier mandatory-planning response for
// ProjectCreateGuidance("p-1", "First"), reconstructed verbatim. The negative
// control below asserts the validator rejects it.
func legacyProjectCreateGuidance() mcp.PatternGuidance {
	return mcp.PatternGuidance{
		NextStepRequired: true,
		StepNumber:       1,
		TotalSteps:       3,
		RequiredActions: []mcp.ActionStep{
			mcp.Step(
				`epics action=create project_id=p-1 name="Epic Name" description="..."`,
				"Create epics to organize major work streams",
			),
			mcp.Step(
				"",
				"Define project scope and initial objectives",
			),
			mcp.Step(
				`releases action=create project_id=p-1 name="v0.1.0" description="..."`,
				"Create a release to track deliverables",
			),
		},
		Guidance: "Project 'First' created. Next: create epics to organize major work streams, and a release to track deliverables.",
	}
}

// TestProjectCreateGuidance_Contract pins the exact fixed output for
// ProjectCreateGuidance("p-1", "First") and asserts the contract validator is
// clean for it.
func TestProjectCreateGuidance_Contract(t *testing.T) {
	got := guidance.ProjectCreateGuidance("p-1", "First")

	wantActions := []mcp.ActionStep{
		mcp.Step(
			`tasks action=create project_id=p-1 name="Task Title" description="..." acceptance_criteria="..."`,
			"Create a project-only task with acceptance criteria (uses the project's Backlog journey; no release or epic needed)",
		),
	}

	if got.NextStepRequired != false {
		t.Errorf("NextStepRequired = %v, want false (project creation is not a required next step)", got.NextStepRequired)
	}
	if got.StepNumber != 1 {
		t.Errorf("StepNumber = %d, want 1", got.StepNumber)
	}
	if got.TotalSteps != 1 {
		t.Errorf("TotalSteps = %d, want 1", got.TotalSteps)
	}
	if !reflect.DeepEqual(got.RequiredActions, wantActions) {
		t.Errorf("RequiredActions mismatch\n got: %#v\nwant: %#v", got.RequiredActions, wantActions)
	}
	if vs := projectCreateGuidanceViolations(got); len(vs) != 0 {
		t.Errorf("real guidance violates its own contract: %v", vs)
	}
}

// TestProjectCreateGuidance_ValidatorRejectsLegacy is the negative control: the
// contract validator must reject the reconstructed pre-fix response.
func TestProjectCreateGuidance_ValidatorRejectsLegacy(t *testing.T) {
	legacy := legacyProjectCreateGuidance()
	violations := projectCreateGuidanceViolations(legacy)
	if len(violations) == 0 {
		t.Fatal("validator accepted the legacy (pre-fix) response; negative control is not proving rejection")
	}

	// Pin the specific reasons so the control cannot pass by accident on an
	// unrelated violation.
	joined := strings.Join(violations, "\n")
	for _, want := range []string{
		"next_step_required must be false",
		"required action must not create an epic",
		"required action must not create a release",
		"guidance must name release/epic planning as optional",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("negative control missing expected violation %q; got:\n%s", want, joined)
		}
	}
}
