package embeddedstorage

import (
	"encoding/json"
	"strings"
	"testing"

	plugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// TestDeployGate_CancelledTasksExcludedFromCompleteness locks the deploy
// gate's completeness basis to countable (non-cancelled) tasks. Cancelled
// is terminal-but-not-completed — e.g. premise-check cancellations whose
// disposition evidence lives in the cancellation record. Before the fix,
// buildReleaseDeployEvidence counted TaskCount = len(tasks) while only
// status==completed incremented CompletedTaskCount, so a release carrying
// cancelled tasks tripped a false-positive critical completeness violation
// (first hit live by the cross-repo queue-drain release 2026-07-04:
// 25 cancelled + 19 completed read as "25 task(s) not yet completed").
// Mirrors TestDeployGate_AllowsWhenAllTasksComplete: git_state remains the
// expected residual barrier in the fresh no-upstream test repo; the
// assertion is that completeness does NOT fire.
func TestDeployGate_CancelledTasksExcludedFromCompleteness(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	repoName := withCleanGitCwd(t)

	var release model.Release
	releaseRaw, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "releases",
		Body: model.CreateRelease{
			ProjectID: projectID,
			Name:      "v-cancelled-basis",
			Status:    "in_progress",
			Labels:    []string{"repo:" + repoName},
		},
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	if err := json.Unmarshal(releaseRaw, &release); err != nil {
		t.Fatalf("unmarshal release: %v", err)
	}

	createTask := func(title string) model.Task {
		return *seedDeployGateTask(t, store, projectID, release.ID, title)
	}

	done := createTask("done work")
	setTaskStatusForDeployGate(t, transport, done.ID, model.TaskStatusCompleted)
	obsolete := createTask("premise-cancelled nit")
	setTaskStatusForDeployGate(t, transport, obsolete.ID, model.TaskStatusCancelled)

	pe := sendStorageErrAsProtocolError(t, transport, "update", plugin.EntityRequest{
		Entity: "releases",
		ID:     release.ID,
		Body: model.UpdateRelease{
			Status: stringPtr("deployed"),
		},
	})
	if pe.Code != "GATE_BLOCKED" {
		t.Fatalf("expected GATE_BLOCKED on no-upstream worktree, got code=%q msg=%s", pe.Code, pe.Message)
	}
	if strings.Contains(pe.Message, "completeness") {
		t.Errorf("completeness must not fire when the only non-completed tasks are cancelled; got: %s", pe.Message)
	}
	if strings.Contains(pe.Message, "premise-cancelled nit") {
		t.Errorf("cancelled task title must not be reported incomplete; got: %s", pe.Message)
	}
	if !strings.Contains(pe.Message, "git_state") {
		t.Errorf("expected git_state to remain the residual barrier; got: %s", pe.Message)
	}
}

// TestDeployGate_CancelledPlusTodoStillBlocks proves the fix does not
// weaken the gate: a genuinely-open task alongside cancelled ones still
// trips completeness and is named.
func TestDeployGate_CancelledPlusTodoStillBlocks(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	repoName := withCleanGitCwd(t)

	var release model.Release
	releaseRaw, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "releases",
		Body: model.CreateRelease{
			ProjectID: projectID,
			Name:      "v-cancelled-plus-todo",
			Status:    "in_progress",
			Labels:    []string{"repo:" + repoName},
		},
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	if err := json.Unmarshal(releaseRaw, &release); err != nil {
		t.Fatalf("unmarshal release: %v", err)
	}

	createTask := func(title string) model.Task {
		return *seedDeployGateTask(t, store, projectID, release.ID, title)
	}

	cancelled := createTask("cancelled nit")
	setTaskStatusForDeployGate(t, transport, cancelled.ID, model.TaskStatusCancelled)
	createTask("forgotten todo")

	pe := sendStorageErrAsProtocolError(t, transport, "update", plugin.EntityRequest{
		Entity: "releases",
		ID:     release.ID,
		Body: model.UpdateRelease{
			Status: stringPtr("deployed"),
		},
	})
	if pe.Code != "GATE_BLOCKED" {
		t.Fatalf("expected GATE_BLOCKED, got code=%q msg=%s", pe.Code, pe.Message)
	}
	if !strings.Contains(pe.Message, "completeness") {
		t.Errorf("expected completeness violation for the open todo; got: %s", pe.Message)
	}
	if !strings.Contains(pe.Message, "forgotten todo") {
		t.Errorf("expected the open task named in the violation; got: %s", pe.Message)
	}
	if strings.Contains(pe.Message, "cancelled nit") {
		t.Errorf("cancelled task title must not be reported incomplete; got: %s", pe.Message)
	}
}
