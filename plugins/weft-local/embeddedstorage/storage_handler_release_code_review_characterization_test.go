package embeddedstorage

import (
	"context"
	"strings"
	"testing"

	plugin "wefthq.dev/weft/internal/plugin"
	releasegate "wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	taskservice "wefthq.dev/weft/plugins/weft-local/internal/service"
)

// Characterizes the current missing-evidence refusal with real local storage
// and production evidence construction; later work adds a reachable producer.
func TestReleaseShippedCharacterization_MissingCodeReviewRefused(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)
	releaseID := createReleaseWithCompletedTasksForGate(t, transport, store, projectID, "characterization-no-review")
	ctx := context.Background()
	latest, err := store.GetLatestReviewResult(ctx, releaseID, model.ReviewTypeCode)
	if err != nil || latest != nil {
		t.Fatalf("fixture must have no code review: latest=%+v error=%v", latest, err)
	}
	evidence, err := buildReleaseDeployEvidence(ctx, store, releaseID, taskservice.ReleaseTransitionIntent{})
	if err != nil {
		t.Fatalf("production evidence builder: %v", err)
	}
	input, ok := evidence.Data.(releasegate.ReleaseDeployInput)
	if !ok {
		t.Fatalf("unexpected evidence type %T", evidence.Data)
	}
	if input.TaskCount != 1 || input.CompletedTaskCount != 1 || len(input.IncompleteTaskTitles) != 0 {
		t.Fatalf("fixture must have one completed task: %+v", input)
	}
	if input.Resolution.Status != releasegate.ResolutionResolved || len(input.Resolution.Roots) != 1 {
		t.Fatalf("target repository must resolve: %+v", input.Resolution)
	}
	if !input.CodeReview.Required || input.CodeReview.LatestVerdict != "" || input.CodeReview.AllowSkipFlag || input.DependencyOrder.Blocked {
		t.Fatalf("unexpected code/dependency evidence: %+v", input)
	}
	result, err := runReleaseShippedGate(ctx, evidence)
	if err != nil {
		t.Fatalf("production shipment gate: %v", err)
	}
	if result.Passed || len(result.Violations) != 1 {
		t.Fatalf("missing code review must be the sole refusal, got %+v", result)
	}
	violation := result.Violations[0]
	if violation.Type != "code_review" || violation.Severity != "critical" || !strings.Contains(violation.Description, "no release-scoped code review on file") {
		t.Fatalf("want critical missing code_review violation, got %+v", violation)
	}

	pe := sendStorageErrAsProtocolError(t, transport, "update", plugin.EntityRequest{
		Entity: "releases", ID: releaseID,
		Body: model.UpdateRelease{Status: stringPtr("deployed")},
	})
	if pe.Code != "GATE_BLOCKED" || !strings.Contains(pe.Message, "code_review") || !strings.Contains(pe.Message, "no release-scoped code review") {
		t.Fatalf("transition must refuse for missing code review, got %+v", pe)
	}
	for _, other := range []string{"git_state", "operability", "completeness", "release_dependencies"} {
		if strings.Contains(pe.Message, other) {
			t.Fatalf("unexpected independent refusal %q: %s", other, pe.Message)
		}
	}
	release, err := store.GetRelease(ctx, releaseID)
	if err != nil || release.Status != "in_progress" {
		t.Fatalf("refused transition must preserve status: release=%+v error=%v", release, err)
	}
}
