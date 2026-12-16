package embeddedstorage

import (
	"context"
	"strings"
	"testing"

	plugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

// Regression (a): a release that DEPENDS ON a cancelled release is refused at
// deploy by the release_dependencies subcheck. The refusal must name the
// dependency, its cancelled status, and both remedies: deliver it, or remove
// the dependency.
func TestDeployGate_DependsOnCancelledRelease_Refused(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)
	blocker := createDeployReadyRelease(t, transport, store, projectID, "cancel-blocker")
	cancelled := "cancelled"
	if _, err := store.UpdateRelease(context.Background(), blocker, model.UpdateRelease{Status: &cancelled}); err != nil {
		t.Fatalf("cancel blocker: %v", err)
	}
	dependent := createDeployReadyRelease(t, transport, store, projectID, "cancel-dependent")
	addReleaseDependency(t, store, dependent, blocker)

	res, err := deployVerdict(t, store, dependent)
	for _, want := range []string{"cancel-blocker", "status cancelled", "Deploy them first", "remove_dep"} {
		requireDependencyRefusal(t, res, err, want)
	}

	pe := sendStorageErrAsProtocolError(t, transport, "update", plugin.EntityRequest{
		Entity: "releases", ID: dependent, Body: model.UpdateRelease{Status: stringPtr("deployed")},
	})
	if pe.Code != "GATE_BLOCKED" {
		t.Fatalf("expected GATE_BLOCKED while a depended-on release is cancelled, got code=%q msg=%s", pe.Code, pe.Message)
	}
	for _, want := range []string{"release_dependencies", "cancel-blocker", "status cancelled", "Deploy them first", "remove_dep"} {
		if !strings.Contains(pe.Message, want) {
			t.Errorf("cancelled-dependency refusal must name %q, got: %s", want, pe.Message)
		}
	}
}

// Regression (b): the original user report. In one train, phase 1 is CANCELLED
// and phase 2 carries NO dependency edge, so phase 2's task is claimed and the
// release deploys. The deploy gate evaluates no violation at all. train: and
// phase: labels group and number releases and block nothing (KB 17e65ab5).
func TestDeployGate_UserReport_CancelledLowerPhaseDoesNotBlockDeploy(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)

	phase1 := createDeployReadyRelease(t, transport, store, projectID, "ur-phase-1", "train:ur", "phase:1")
	cancelled := "cancelled"
	if _, err := store.UpdateRelease(context.Background(), phase1, model.UpdateRelease{Status: &cancelled}); err != nil {
		t.Fatalf("cancel phase 1: %v", err)
	}

	phase2 := createDeployReadyRelease(t, transport, store, projectID, "ur-phase-2", "train:ur", "phase:2")
	task := seedDeployGateTask(t, store, projectID, phase2, "claim then complete")
	if _, err := service.NewTaskService(service.DepsFromFullStore(store)).Claim(context.Background(), task.ID, "agent"); err != nil {
		t.Fatalf("claim a phase-2 task while phase 1 is cancelled: %v (labels block nothing, KB 17e65ab5)", err)
	}
	setTaskStatusForDeployGate(t, transport, task.ID, model.TaskStatusCompleted)

	// The only advisory is the accepted review decision: no label ordering and
	// no release-dependency refusal.
	res, err := deployVerdict(t, store, phase2)
	if err != nil {
		t.Fatalf("deploy evidence for the untangled phase-2 release: %v", err)
	}
	if !res.Passed || len(res.Violations) != 1 || res.Violations[0].Type != "code_review_decision" || res.Violations[0].Severity != "info" {
		t.Fatalf("phase-2 deploy behind a cancelled phase-1 sibling must pass cleanly; passed=%v violations=%+v", res.Passed, res.Violations)
	}
	if err := deployRelease(t, transport, phase2); err != nil {
		t.Fatalf("deploy phase 2 after phase 1 was cancelled: %v", err)
	}
}
