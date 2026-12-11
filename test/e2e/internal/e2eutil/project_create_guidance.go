package e2eutil

import (
	"encoding/json"
	"strings"
	"testing"
)

// AssertProjectCreateGuidance checks the pattern_guidance block of a decoded
// MCP projects create response.
// A new project must not mark epic or release creation required: its only
// required action is a project-only task create, next_step_required is false,
// and release/epic planning is named as optional in the guidance text.
//
// A negative-control subtest runs the same contract against the earlier
// mandatory-planning response and requires it to be rejected.
func AssertProjectCreateGuidance(t *testing.T, project map[string]any) {
	t.Helper()
	assertProjectCreateGuidance(t, project, "tasks action=create project_id=")
}

// AssertCLIProjectCreateGuidance checks the CLI form and returns the action to run.
func AssertCLIProjectCreateGuidance(t *testing.T, project map[string]any) string {
	t.Helper()
	return assertProjectCreateGuidance(t, project, "weft tasks create --project-id ")
}

func assertProjectCreateGuidance(t *testing.T, project map[string]any, commandPrefix string) string {
	t.Helper()

	projectID, _ := project["id"].(string)
	if projectID == "" {
		t.Fatalf("projects create response has no id: %#v", project)
	}
	pg, ok := project["pattern_guidance"].(map[string]any)
	if !ok {
		t.Fatalf("projects create response has no pattern_guidance object: %#v", project)
	}

	wantPrefix := commandPrefix + projectID + " "
	valid := t.Run("real response satisfies contract", func(t *testing.T) {
		if vs := projectCreateGuidanceViolations(pg, wantPrefix); len(vs) != 0 {
			t.Errorf("real response violates contract:\n%s", strings.Join(vs, "\n"))
		}
	})

	t.Run("legacy response is rejected", func(t *testing.T) {
		vs := projectCreateGuidanceViolations(legacyProjectCreateGuidance(t, projectID), wantPrefix)
		joined := strings.Join(vs, "\n")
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
	})
	if !valid {
		t.FailNow()
	}
	return pg["required_actions"].([]any)[0].(map[string]any)["command"].(string)
}

// projectCreateGuidanceViolations returns every way pg departs from the
// project-create contract; an empty result means it satisfies it.
func projectCreateGuidanceViolations(pg map[string]any, wantPrefix string) []string {
	var violations []string

	if got, ok := pg["next_step_required"].(bool); !ok || got {
		violations = append(violations, "next_step_required must be false for a new project")
	}

	actions, ok := pg["required_actions"].([]any)
	if !ok {
		return append(violations, "required_actions is not an array")
	}
	if len(actions) != 1 {
		violations = append(violations, "must have exactly one required action (a project-only task create)")
	}
	for _, a := range actions {
		step, ok := a.(map[string]any)
		if !ok {
			violations = append(violations, "required_actions entry is not an object")
			continue
		}
		cmd, _ := step["command"].(string)
		switch {
		case strings.Contains(cmd, "epics action="):
			violations = append(violations, "required action must not create an epic: "+cmd)
		case strings.Contains(cmd, "releases action="):
			violations = append(violations, "required action must not create a release: "+cmd)
		case !strings.HasPrefix(cmd, wantPrefix):
			violations = append(violations, "required action must be a project-only task create: "+cmd)
		}
	}

	guidance, _ := pg["guidance"].(string)
	if !strings.Contains(strings.ToLower(guidance), "optional") {
		violations = append(violations, "guidance must name release/epic planning as optional")
	}
	return violations
}

// legacyProjectCreateGuidance is the earlier mandatory-planning pattern_guidance
// object, verbatim apart from the project id.
func legacyProjectCreateGuidance(t *testing.T, projectID string) map[string]any {
	t.Helper()
	blob := `{"next_step_required":true,"step_number":1,"total_steps":3,"required_actions":[` +
		`{"command":"epics action=create project_id=` + projectID + ` name=\"Epic Name\" description=\"...\"","description":"Create epics to organize major work streams"},` +
		`{"command":"","description":"Define project scope and initial objectives"},` +
		`{"command":"releases action=create project_id=` + projectID + ` name=\"v0.1.0\" description=\"...\"","description":"Create a release to track deliverables"}],` +
		`"guidance":"Project 'First' created. Next: create epics to organize major work streams, and a release to track deliverables."}`
	var pg map[string]any
	if err := json.Unmarshal([]byte(blob), &pg); err != nil {
		t.Fatalf("decoding legacy pattern_guidance: %v", err)
	}
	return pg
}
