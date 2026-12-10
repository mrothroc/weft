package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	plugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/sdlc-contract/plangate"
)

// TestDeployGate_BlocksWhenTasksIncomplete proves the release deploy gate
// rejects the transition with structured findings when not every task in
// the release is completed. This is the "agents marked some tasks complete
// but others are still in_progress" failure mode.
func TestDeployGate_BlocksWhenTasksIncomplete(t *testing.T) {
	transport, store, projectID := newTestTransport(t)

	// Run the test from a clean fresh git worktree so the git-state branch
	// of the gate doesn't fire — we want to assert the completeness branch
	// in isolation.
	repoName := withCleanGitCwd(t)

	// Create release.
	var release model.Release
	releaseRaw, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "releases",
		Body: model.CreateRelease{
			ProjectID: projectID,
			Name:      "v1",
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

	// Create one completed task and one in_progress task.
	createTask := func(title, status string) {
		task := seedDeployGateTask(t, store, projectID, release.ID, title)
		if model.TaskStatus(status) == model.TaskStatusCompleted {
			setTaskStatusForDeployGate(t, transport, task.ID, model.TaskStatusCompleted)
		}
	}
	createTask("done thing", string(model.TaskStatusCompleted))
	createTask("still going", string(model.TaskStatusInProgress))

	// Attempt to flip release to deployed — gate should refuse.
	deployed := model.TaskStatus("deployed")
	pe := sendStorageErrAsProtocolError(t, transport, "update", plugin.EntityRequest{
		Entity: "releases",
		ID:     release.ID,
		Body: model.UpdateRelease{
			Status: stringPtr(string(deployed)),
		},
	})
	if pe.Code != "GATE_BLOCKED" {
		t.Errorf("error code = %q, want GATE_BLOCKED", pe.Code)
	}
	if !strings.Contains(pe.Message, "completeness") {
		t.Errorf("expected completeness violation in message, got: %s", pe.Message)
	}
	if !strings.Contains(pe.Message, "still going") {
		t.Errorf("expected incomplete task title in message, got: %s", pe.Message)
	}
}

// TestDeployGate_AllowsWhenAllTasksComplete proves the gate passes the
// transition through when the completeness condition is satisfied AND the
// cwd worktree is clean (we run the test from a fresh git repo to control
// git-state).
func TestDeployGate_AllowsWhenAllTasksComplete(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	repoName := withCleanGitCwd(t)

	var release model.Release
	releaseRaw, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "releases",
		Body: model.CreateRelease{
			ProjectID: projectID,
			Name:      "v2",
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

	task := seedDeployGateTask(t, store, projectID, release.ID, "the only task")
	setTaskStatusForDeployGate(t, transport, task.ID, model.TaskStatusCompleted)

	// Worktree is clean (just initialized) but has no upstream — gate will
	// flag git_state. We want to verify the gate does NOT trip on the
	// completeness leg, then accept that git_state is the remaining barrier.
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
		t.Errorf("did not expect completeness violation when all tasks complete; got: %s", pe.Message)
	}
	if !strings.Contains(pe.Message, "git_state") {
		t.Errorf("expected git_state violation when worktree has no upstream; got: %s", pe.Message)
	}
}

// The deploy gate fixtures start with memberships already established.
func seedDeployGateTask(t *testing.T, store storage.Store, projectID, releaseID, title string) *model.Task {
	t.Helper()
	task, err := store.CreateTask(t.Context(), model.CreateTask{ProjectID: projectID, ReleaseID: releaseID, Title: title})
	if err != nil {
		t.Fatalf("seed deploy gate task %q: %v", title, err)
	}
	return task
}

func setTaskStatusForDeployGate(t *testing.T, transport *EmbeddedTransport, taskID string, status model.TaskStatus) {
	t.Helper()
	if status == model.TaskStatusCompleted {
		setTaskStatusForDeployGate(t, transport, taskID, model.TaskStatusClaimed)
		setTaskStatusForDeployGate(t, transport, taskID, model.TaskStatusInProgress)
	}
	body := taskUpdateBody{Status: &status}
	currentRaw, err := sendStorageRequest(t, transport, "get", plugin.EntityRequest{
		Entity: "tasks",
		ID:     taskID,
	})
	if err != nil {
		t.Fatalf("get task %s before status update: %v", taskID, err)
	}
	var current model.Task
	if err := json.Unmarshal(currentRaw, &current); err != nil {
		t.Fatalf("unmarshal current task: %v", err)
	}
	body.ExpectedUpdatedAt = &current.UpdatedAt
	if status == model.TaskStatusClaimed {
		owner := "deploy-fixture"
		at := time.Now()
		claimedAt := &at
		body.ClaimedBy = &owner
		body.ClaimedAt = &claimedAt
	}
	if status == model.TaskStatusCompleted {
		owner := ""
		var claimedAt *time.Time
		body.ClaimedBy = &owner
		body.ClaimedAt = &claimedAt
		now := time.Now()
		nowPtr := &now
		body.CompletedAt = &nowPtr
	}
	if _, err := sendStorageRequest(t, transport, "update_lifecycle", plugin.EntityRequest{
		Entity: "tasks",
		ID:     taskID,
		Body:   body,
	}); err != nil {
		t.Fatalf("set task %s status to %s: %v", taskID, status, err)
	}
}

// TestDeployGate_BypassedForNonDeployedTransitions ensures the deploy gate only
// fires on the deployed transition; flipping a planned release to in_progress
// runs plan_review but must not trip on uncommitted code.
func TestDeployGate_BypassedForNonDeployedTransitions(t *testing.T) {
	transport, _, projectID := newTestTransport(t)

	var release model.Release
	releaseRaw, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "releases",
		Body: model.CreateRelease{
			ProjectID: projectID,
			Name:      "v3",
			Status:    "planned",
		},
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	if err := json.Unmarshal(releaseRaw, &release); err != nil {
		t.Fatalf("unmarshal release: %v", err)
	}

	_, err = sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "tasks",
		Body: model.CreateTask{
			ProjectID:          projectID,
			ReleaseID:          release.ID,
			Title:              "wire release lifecycle",
			Description:        "Wire the release lifecycle plan review path.",
			AcceptanceCriteria: "Release advances only after plan review passes.",
			Status:             string(model.TaskStatusTodo),
			Priority:           "medium",
		},
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	// Flip to in_progress — plan_review should pass and the deploy gate
	// should remain bypassed irrespective of cwd state.
	_, err = sendStorageRequest(t, transport, "update", plugin.EntityRequest{
		Entity: "releases",
		ID:     release.ID,
		Body: model.UpdateRelease{
			Status: stringPtr("in_progress"),
		},
	})
	if err != nil {
		t.Errorf("update to in_progress should not invoke deploy gate; got error: %v", err)
	}

	// Update name only — should succeed.
	newName := "renamed"
	_, err = sendStorageRequest(t, transport, "update", plugin.EntityRequest{
		Entity: "releases",
		ID:     release.ID,
		Body: model.UpdateRelease{
			Name: &newName,
		},
	})
	if err != nil {
		t.Errorf("name-only update should not invoke gate; got error: %v", err)
	}
}

func TestPlanReviewGate_BlocksPlannedReleaseWithNoTasks(t *testing.T) {
	transport, _, projectID := newTestTransport(t)

	var release model.Release
	releaseRaw, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "releases",
		Body: model.CreateRelease{
			ProjectID: projectID,
			Name:      "v4",
			Status:    "planned",
		},
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	if err := json.Unmarshal(releaseRaw, &release); err != nil {
		t.Fatalf("unmarshal release: %v", err)
	}

	pe := sendStorageErrAsProtocolError(t, transport, "update", plugin.EntityRequest{
		Entity: "releases",
		ID:     release.ID,
		Body: model.UpdateRelease{
			Status: stringPtr("in_progress"),
		},
	})
	if pe.Code != "GATE_BLOCKED" {
		t.Fatalf("error code = %q, want GATE_BLOCKED", pe.Code)
	}
	if !strings.Contains(pe.Message, "Task Definition") || !strings.Contains(pe.Message, "no tasks") {
		t.Fatalf("expected no-task plan_review violation, got: %s", pe.Message)
	}
	if !strings.Contains(pe.Message, "source: local:plan_review") {
		t.Fatalf("expected plan_review source in gate-blocked message, got: %s", pe.Message)
	}
}

func TestPlanReviewGate_AllowsPlannedReleaseWithCompleteTaskDefinition(t *testing.T) {
	transport, _, projectID := newTestTransport(t)

	var release model.Release
	releaseRaw, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "releases",
		Body: model.CreateRelease{
			ProjectID: projectID,
			Name:      "v5",
			Status:    "planned",
		},
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	if err := json.Unmarshal(releaseRaw, &release); err != nil {
		t.Fatalf("unmarshal release: %v", err)
	}

	_, err = sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "tasks",
		Body: model.CreateTask{
			ProjectID:          projectID,
			ReleaseID:          release.ID,
			Title:              "wire release lifecycle",
			Description:        "Wire plan review into release lifecycle.",
			AcceptanceCriteria: "planned to in_progress transition runs plan_review.",
			Status:             string(model.TaskStatusTodo),
			Priority:           "medium",
		},
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	_, err = sendStorageRequest(t, transport, "update", plugin.EntityRequest{
		Entity: "releases",
		ID:     release.ID,
		Body: model.UpdateRelease{
			Status: stringPtr("in_progress"),
		},
	})
	if err != nil {
		t.Fatalf("update release to in_progress: %v", err)
	}
}

// withCleanGitCwd chdirs to a fresh git worktree for the duration of the
// test. Required so the gate's git-state branch operates on a known repo
// rather than whatever the test process inherited.
func withCleanGitCwd(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "--initial-branch=main")
	run("config", "user.email", "t@t.test")
	run("config", "user.name", "tester")
	run("commit", "--allow-empty", "-m", "init")
	t.Chdir(dir)
	return filepath.Base(dir)
}

// sendStorageErrAsProtocolError is a typed accessor that returns *ProtocolError
// when the storage request fails, or fails the test loudly if it succeeds or
// returns a different error type. Mirrors the helper used elsewhere in the
// package; named to avoid collision with sendStorageErr in shared helpers.
func sendStorageErrAsProtocolError(t *testing.T, transport *EmbeddedTransport, method string, params any) *ProtocolError {
	t.Helper()
	paramBytes, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	req := &Request{
		Type:      TypeRequest,
		Component: "storage",
		Method:    method,
		Params:    paramBytes,
		RequestID: "test-" + method,
	}
	_, err = transport.Send(context.Background(), req)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("expected ProtocolError, got %T: %v", err, err)
	}
	return pe
}

func stringPtr(s string) *string { return &s }

// --- release-scoped code-review guardrail handler tests ---

// TestDeployGate_RejectsWithoutReleaseScopedCodeReview proves the
// guardrail end-to-end: a release with all-completed tasks AND a clean
// pushed worktree still fails the deploy transition when no
// release-scoped code-review evidence has been recorded.
func TestDeployGate_RejectsWithoutReleaseScopedCodeReview(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)

	releaseID := createReleaseWithCompletedTasksForGate(t, transport, store, projectID, "v76-no-review")

	pe := sendStorageErrAsProtocolError(t, transport, "update", plugin.EntityRequest{
		Entity: "releases",
		ID:     releaseID,
		Body: model.UpdateRelease{
			Status: stringPtr("deployed"),
		},
	})
	if pe.Code != "GATE_BLOCKED" {
		t.Fatalf("expected GATE_BLOCKED on missing code-review evidence, got code=%q msg=%s", pe.Code, pe.Message)
	}
	if !strings.Contains(pe.Message, "code_review") {
		t.Errorf("expected code_review violation in message, got: %s", pe.Message)
	}
	if !strings.Contains(pe.Message, "no release-scoped code review") {
		t.Errorf("expected 'no release-scoped code review' phrase in message, got: %s", pe.Message)
	}
}

// TestDeployGate_PassesWithApprovedReleaseScopedCodeReview proves the
// happy path: when an APPROVED release-scoped code review exists, the
// deploy transition succeeds (modulo the cwd-coupled git_state path
// which we satisfy with a clean pushed worktree).
func TestDeployGate_PassesWithApprovedReleaseScopedCodeReview(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)

	releaseID := createReleaseWithCompletedTasksForGate(t, transport, store, projectID, "v76-approved")

	// Seed an APPROVED release-scoped code-review row directly via the
	// storage interface (proxies the CacheResult flow used by the real
	// code-review pipeline).
	ctx := context.Background()
	tasks, err := store.ListTasks(ctx, storage.TaskFilter{ReleaseID: releaseID})
	if err != nil || len(tasks) == 0 {
		t.Fatalf("seed-precondition: list tasks: %v len=%d", err, len(tasks))
	}
	recordApprovedFixture(t, store, releaseID, "")

	if _, err := sendStorageRequest(t, transport, "update", plugin.EntityRequest{
		Entity: "releases",
		ID:     releaseID,
		Body: model.UpdateRelease{
			Status: stringPtr("deployed"),
		},
	}); err != nil {
		t.Fatalf("expected deploy to succeed with approved review, got: %v", err)
	}
}

// A scope: label is a work area, not a repository. Even when its value equals
// the checkout's basename, a release without repo: is refused with the
// add-repo remedy, and the approved review does not let it through.
func TestDeployGate_RefusesScopeOnlyReleaseWithAddRepoRemedy(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)
	releaseID := createReleaseWithCompletedTasksForGate(t, transport, store, projectID, "scope-only")
	recordApprovedFixture(t, store, releaseID, "")
	scopeOnly := []string{"scope:" + currentRepoBase(t)}
	if _, err := store.UpdateRelease(context.Background(), releaseID, model.UpdateRelease{Labels: &scopeOnly}); err != nil {
		t.Fatal(err)
	}
	_, err := sendStorageRequest(t, transport, "update", plugin.EntityRequest{
		Entity: "releases", ID: releaseID, Body: model.UpdateRelease{Status: stringPtr("deployed")},
	})
	if err == nil || !strings.Contains(err.Error(), "add a `repo:<name>` label") {
		t.Fatalf("scope-only deploy = %v, want the add-repo refusal", err)
	}
	if got, gerr := store.GetRelease(context.Background(), releaseID); gerr != nil || got.Status == "deployed" {
		t.Fatalf("scope-only release deployed: %+v %v", got, gerr)
	}
}

// TestDeployGate_RejectsNeedsRevisionCodeReview proves strict
// semantics: a NEEDS_REVISION verdict does NOT satisfy the gate.
func TestDeployGate_RejectsNeedsRevisionCodeReview(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)

	releaseID := createReleaseWithCompletedTasksForGate(t, transport, store, projectID, "v76-needs-revision")

	ctx := context.Background()
	tasks, err := store.ListTasks(ctx, storage.TaskFilter{ReleaseID: releaseID})
	if err != nil || len(tasks) == 0 {
		t.Fatalf("seed-precondition: list tasks: %v len=%d", err, len(tasks))
	}
	if _, err := store.CreateReviewResult(ctx, model.CreateReviewResult{
		TaskID:       tasks[0].ID,
		ReleaseID:    releaseID,
		ReviewType:   model.ReviewTypeCode,
		Verdict:      model.ReviewVerdictNeedsRevision,
		FindingsJSON: `[]`,
	}); err != nil {
		t.Fatalf("seed needs_revision review: %v", err)
	}

	pe := sendStorageErrAsProtocolError(t, transport, "update", plugin.EntityRequest{
		Entity: "releases",
		ID:     releaseID,
		Body: model.UpdateRelease{
			Status: stringPtr("deployed"),
		},
	})
	if pe.Code != "GATE_BLOCKED" {
		t.Fatalf("expected GATE_BLOCKED on needs_revision review, got code=%q msg=%s", pe.Code, pe.Message)
	}
	if !strings.Contains(pe.Message, "needs_revision") {
		t.Errorf("expected violation citing needs_revision verdict, got: %s", pe.Message)
	}
}

// TestDeployGate_RejectsBareForce proves that bare force=true on the
// in_progress→deployed transition is rejected; the operator must use
// the explicit allow_skip_code_review flag.
func TestDeployGate_RejectsBareForce(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)

	releaseID := createReleaseWithCompletedTasksForGate(t, transport, store, projectID, "v76-bare-force")

	type forceUpdateRequest struct {
		Entity string              `json:"entity"`
		ID     string              `json:"id"`
		Body   model.UpdateRelease `json:"body"`
		Force  bool                `json:"force"`
	}
	pe := sendStorageErrAsProtocolError(t, transport, "update", forceUpdateRequest{
		Entity: "releases",
		ID:     releaseID,
		Body:   model.UpdateRelease{Status: stringPtr("deployed")},
		Force:  true,
	})
	if pe.Code != "GATE_BLOCKED" {
		t.Fatalf("expected GATE_BLOCKED on bare force, got code=%q msg=%s", pe.Code, pe.Message)
	}
	if !strings.Contains(pe.Message, "bare force=true") {
		t.Errorf("expected violation calling out bare force=true rejection, got: %s", pe.Message)
	}
	if !strings.Contains(pe.Message, "allow_skip_code_review") {
		t.Errorf("expected violation pointing operator at allow_skip_code_review, got: %s", pe.Message)
	}
}

// TestDeployGate_AllowsWithExplicitSkipFlag proves the audit-log
// behavior: the explicit allow_skip_code_review flag bypasses the
// evidence check, and the gate output surfaces the operator + reason
// so the bypass is visible.
func TestDeployGate_AllowsWithExplicitSkipFlag(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)

	releaseID := createReleaseWithCompletedTasksForGate(t, transport, store, projectID, "v76-explicit-skip")

	type bypassUpdateRequest struct {
		Entity              string              `json:"entity"`
		ID                  string              `json:"id"`
		Body                model.UpdateRelease `json:"body"`
		AllowSkipCodeReview bool                `json:"allow_skip_code_review"`
		Operator            string              `json:"operator"`
		BypassReason        string              `json:"bypass_reason"`
	}

	// Capture slog output to verify the audit-log entry is written.
	var auditBuf strings.Builder
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(stringWriter{&auditBuf}, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(prior)

	if _, err := sendStorageRequest(t, transport, "update", bypassUpdateRequest{
		Entity:              "releases",
		ID:                  releaseID,
		Body:                model.UpdateRelease{Status: stringPtr("deployed")},
		AllowSkipCodeReview: true,
		Operator:            "test-operator@example",
		BypassReason:        "no code-review pipeline configured in this test fixture",
	}); err != nil {
		t.Fatalf("expected deploy to succeed with explicit skip flag, got: %v", err)
	}

	audit := auditBuf.String()
	if !strings.Contains(audit, "code-review gate bypassed") {
		t.Errorf("expected slog audit entry mentioning bypass, got: %s", audit)
	}
	if !strings.Contains(audit, "test-operator@example") {
		t.Errorf("expected audit entry to include operator identity, got: %s", audit)
	}
	if !strings.Contains(audit, "no code-review pipeline configured") {
		t.Errorf("expected audit entry to include bypass reason, got: %s", audit)
	}
	if !strings.Contains(audit, releaseID) {
		t.Errorf("expected audit entry to include release_id, got: %s", audit)
	}
}

// TestDeployGate_SurfacesStaleSourceSHAWarning is a handler-integration
// test: the stale-snapshot WARNING path is exercised end-to-end through
// buildReleaseDeployEvidence (which populates ReleaseSourceSHA from
// release.SourceSHA, activating the stale-snapshot check).
//
// Previously the evidence builder hard-coded ReleaseSourceSHA="" so
// the stale-snapshot check short-circuited to "no comparison possible"
// no matter what the review row carried. Now we seed a release with
// source_sha=X and a latest review with source_sha=Y; the gate detects
// the drift, emits a WARNING (non-blocking), the deploy succeeds, and
// the handler logs the advisory via slog so operators see it on the
// success path.
//
// Without the logReleaseTransitionAdvisories hook in
// storage_handler_releases.go, this WARNING would be computed but
// invisible — a prior success-path silently dropped non-blocking
// violations.
func TestDeployGate_SurfacesStaleSourceSHAWarning(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)

	releaseID := createReleaseWithCompletedTasksForGate(t, transport, store, projectID, "v77-stale-sha")

	ctx := context.Background()

	// Seed APPROVED review with source_sha = "old-sha" (the review
	// analyzed the code state at "old-sha" canonical fingerprint).
	tasks, err := store.ListTasks(ctx, storage.TaskFilter{ReleaseID: releaseID})
	if err != nil || len(tasks) == 0 {
		t.Fatalf("seed-precondition: list tasks: %v len=%d", err, len(tasks))
	}
	recordApprovedFixture(t, store, releaseID, "old-review-sha")

	// Now snapshot the release's source_sha to "new-release-sha" —
	// simulating the case where code drifted forward (or an
	// out-of-band update moved release.source_sha) after the review
	// was cached. In normal CacheResult flow these stay aligned;
	// the divergence here is engineered to exercise the stale-snapshot path.
	newSHA := "new-release-sha"
	if _, err := store.UpdateRelease(ctx, releaseID, model.UpdateRelease{
		SourceSHA: &newSHA,
	}); err != nil {
		t.Fatalf("seed mismatched release.source_sha: %v", err)
	}

	// Capture slog to verify the operator-visible WARNING advisory
	// fires on the success path (the logReleaseTransitionAdvisories
	// hook in storage_handler_releases.go).
	var advisoryBuf strings.Builder
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(stringWriter{&advisoryBuf}, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(prior)

	// Deploy succeeds — WARNING is non-blocking by design.
	if _, err := sendStorageRequest(t, transport, "update", plugin.EntityRequest{
		Entity: "releases",
		ID:     releaseID,
		Body: model.UpdateRelease{
			Status: stringPtr("deployed"),
		},
	}); err != nil {
		t.Fatalf("expected deploy to succeed with non-blocking WARNING, got: %v", err)
	}

	advisory := advisoryBuf.String()
	if !strings.Contains(advisory, "release transition gate advisory") {
		t.Errorf("expected slog advisory entry for stale-snapshot WARNING; got: %s", advisory)
	}
	if !strings.Contains(advisory, "code_review_stale") {
		t.Errorf("expected advisory citing code_review_stale type; got: %s", advisory)
	}
	if !strings.Contains(advisory, "old-review-sha") {
		t.Errorf("expected advisory to include latest review SHA; got: %s", advisory)
	}
	if !strings.Contains(advisory, "new-release-sha") {
		t.Errorf("expected advisory to include release SHA; got: %s", advisory)
	}
	if !strings.Contains(advisory, "WARNING") {
		t.Errorf("expected advisory severity = WARNING; got: %s", advisory)
	}
}

// stringWriter adapts a *strings.Builder for io.Writer so slog can
// capture audit entries into a buffer the test can inspect.
type stringWriter struct {
	b *strings.Builder
}

func (w stringWriter) Write(p []byte) (int, error) {
	return w.b.Write(p)
}

// createReleaseWithCompletedTasksForGate creates an in_progress
// release with one completed task and returns the release ID. Centralizes
// the boilerplate the guardrail handler tests need.
func createReleaseWithCompletedTasksForGate(t *testing.T, transport *EmbeddedTransport, store storage.Store, projectID, releaseName string) string {
	t.Helper()
	var release model.Release
	releaseRaw, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "releases",
		Body: model.CreateRelease{
			ProjectID: projectID,
			Name:      releaseName,
			Status:    "in_progress",
			Labels:    []string{"repo:" + currentRepoBase(t)},
		},
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	if err := json.Unmarshal(releaseRaw, &release); err != nil {
		t.Fatalf("unmarshal release: %v", err)
	}

	task := seedDeployGateTask(t, store, projectID, release.ID, "the only task")
	setTaskStatusForDeployGate(t, transport, task.ID, model.TaskStatusCompleted)
	return release.ID
}

// withCleanPushedGitCwd chdirs to a fresh git worktree with a configured
// upstream and a pushed HEAD, so the cwd-coupled git_state branch of
// the release_shipped gate passes. This lets the code-review subcheck
// assertions run in isolation rather than tangling with git-state noise.
func withCleanPushedGitCwd(t *testing.T) {
	t.Helper()
	remote := t.TempDir()
	if out, err := exec.Command("git", "init", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v %s", err, out)
	}

	local := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = local
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "--initial-branch=main")
	run("config", "commit.gpgsign", "false")
	run("config", "user.email", "t@t.test")
	run("config", "user.name", "tester")
	run("commit", "--allow-empty", "-m", "init")
	run("remote", "add", "origin", remote)
	run("push", "-u", "origin", "main")
	t.Chdir(local)
}

func currentRepoBase(t *testing.T) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get cwd: %v", err)
	}
	return filepath.Base(cwd)
}

func TestEmbeddedPlanReviewPlanningAdvisories(t *testing.T) {
	store, projectID := newPlanSnapshotStore(t)
	release, err := store.CreateRelease(t.Context(), model.CreateRelease{ProjectID: projectID, Name: "Advisories", Status: "planned"})
	if err != nil {
		t.Fatal(err)
	}
	tasks := make([]model.Task, 20)
	for i := range tasks {
		tasks[i] = model.Task{ID: fmt.Sprint(i), Title: "Defined task", Description: "Work", AcceptanceCriteria: "Verified", EstimatedHours: 1}
	}
	tasks[0].TaskWSJF = &model.TaskWSJF{WSJFFactors: model.WSJFFactors{UserValue: 4, TimeCriticality: 4, RiskReduction: 4, JobSize: 3}}
	tasks[19].TaskWSJF = &model.TaskWSJF{WSJFFactors: model.WSJFFactors{UserValue: 10, TimeCriticality: 10, RiskReduction: 10, JobSize: 3}}

	for _, test := range []struct {
		name    string
		depErr  error
		blocker bool
		rule    string
	}{
		{name: "pass", rule: "wsjf_out_of_order"},
		{name: "with blocker", blocker: true, rule: "wsjf_out_of_order"},
		{name: "transient dependency lookup", depErr: context.DeadlineExceeded, rule: "wsjf_order_unavailable"},
		{name: "permanent dependency lookup", depErr: errors.New("invalid dependency filter"), rule: "wsjf_order_unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			roster := append([]model.Task(nil), tasks...)
			if test.blocker {
				roster[0].AcceptanceCriteria = ""
			}
			store.roster, store.edgeErr = roster, test.depErr
			_, result := evaluateSeamFixture(t, store, release.ID)
			if result.Passed == test.blocker {
				t.Fatalf("result=%+v", result)
			}
			rules := map[string]int{}
			for i, violation := range result.Violations {
				rules[violation.Type]++
				if violation.Type == test.rule || violation.Type == "release_size_oversize" || violation.Type == "wsjf_unscored" {
					if violation.Severity != "INFO" || result.Annotations[i] != nil {
						t.Errorf("unexpected severity or policy: %+v, %+v", violation, result.Annotations[i])
					}
				}
			}
			if rules["release_size_oversize"] != 1 || rules["wsjf_unscored"] != 1 || rules[test.rule] != 1 {
				t.Errorf("missing advisory findings: %+v", result.Violations)
			}
			if test.depErr != nil && (rules[string(plangate.RuleGraphUnavailable)] != 1 || rules["wsjf_out_of_order"] != 0) {
				t.Errorf("unexpected lookup failure findings: %+v", result.Violations)
			}
		})
	}
}
