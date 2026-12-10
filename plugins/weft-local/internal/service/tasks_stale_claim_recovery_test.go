package service

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/sqlitetest"
)

// seedStuckInProgressTask creates a task and forces it into the legacy
// "stuck" state: status=in_progress with an EMPTY claimed_by. This state is
// the stale empty-agent claim trap. After the in_progress
// non-empty-claimed_by lifecycle invariant AND the DB-level CHECK
// constraint, it can no longer be written through any normal path, so we seed
// it by bypassing the lifecycle CHECK constraints via sqlitetest.ForceTaskStatus,
// representing a row written before the invariant existed.
func seedStuckInProgressTask(t *testing.T, svc *TaskService, store *pluginsqlite.SQLiteStore, projectID string) string {
	t.Helper()
	ctx := context.Background()
	task, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Stuck task"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Force: in_progress with empty claimed_by, bypassing DB-level CHECKs
	// (simulates legacy/pre-invariant data that arrived before the invariant).
	sqlitetest.ForceTaskStatus(t, store, task.ID, "in_progress", "")
	return task.ID
}

// TestRelease_RecoversStuckEmptyClaim is the recovery guard for stale
// empty-agent claims. A task stuck in_progress with
// claimed_by="" must be releasable by ANY agent WITHOUT force — release is the
// recovery boundary; an empty/stale claim has no legitimate owner to match.
// After release the task returns to todo with a cleared claim, and can be
// re-claimed and completed by its assignee through the normal path.
func TestRelease_RecoversStuckEmptyClaim(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	taskID := seedStuckInProgressTask(t, svc, store, projectID)

	// Release by an arbitrary agent (NOT the empty owner) must succeed — the
	// empty/stale claim has no owner to match, so release does not gate on
	// ownership for it.
	released, err := svc.Release(ctx, taskID, "recovery-agent", "clearing stale claim")
	if err != nil {
		t.Fatalf("Release of stuck empty-claim task must succeed without force, got: %v", err)
	}
	if released.Status != model.TaskStatusTodo {
		t.Errorf("status after release = %q, want todo", released.Status)
	}
	if released.ClaimedBy != "" {
		t.Errorf("claimed_by after release = %q, want empty", released.ClaimedBy)
	}

	// Full recovery: the assignee can now claim and complete normally.
	if _, err := svc.Claim(ctx, taskID, "assignee"); err != nil {
		t.Fatalf("Claim by assignee after recovery: %v", err)
	}
	enterCheckedWorkForTest(t, svc, taskID)
	completed, err := svc.Complete(ctx, taskID, "assignee", "recovered and done")
	if err != nil {
		t.Fatalf("Complete by assignee after recovery (no force): %v", err)
	}
	if completed.Status != model.TaskStatusCompleted {
		t.Errorf("status after complete = %q, want completed", completed.Status)
	}
}

// TestLogProgress_RejectsStaleEmptyClaim guards that a stale empty-claim
// in_progress task cannot accept progress: LogProgress must reject it with
// ErrInvalid (pointing at the release+reclaim recovery path).
func TestLogProgress_RejectsStaleEmptyClaim(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	taskID := seedStuckInProgressTask(t, svc, store, projectID)

	_, err := svc.LogProgress(ctx, taskID, "some-agent", 50, "working")
	if err == nil {
		t.Fatal("LogProgress on a stale empty-claim task must be rejected")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid for stale-claim LogProgress, got: %v", err)
	}
}

// TestClaim_RejectsWhitespaceAgentID guards that a whitespace-only agent_id is
// rejected (not persisted as a claim no completer could match) — the
// whitespace variant of the stale empty-agent claim trap.
func TestClaim_RejectsWhitespaceAgentID(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Claim target"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if _, err := svc.Claim(ctx, task.ID, "   "); err == nil {
		t.Fatal("Claim with a whitespace-only agent_id must be rejected")
	} else if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid for whitespace agent_id, got: %v", err)
	}

	// A padded agent_id is accepted and persisted trimmed.
	claimed, err := svc.Claim(ctx, task.ID, "  agent-x  ")
	if err != nil {
		t.Fatalf("Claim with padded agent_id should succeed: %v", err)
	}
	if claimed.ClaimedBy != "agent-x" {
		t.Errorf("claimed_by = %q, want trimmed %q", claimed.ClaimedBy, "agent-x")
	}
}

// TestRelease_HeldClaimStillOwnerGated is the regression guard that the
// empty-claim carve-out does NOT weaken ownership for a legitimately-held
// claim: a task claimed by "owner" cannot be released by a different agent.
// (Only an empty/stale claim is recoverable by anyone; a real claim still
// requires owner-match.)
func TestRelease_HeldClaimStillOwnerGated(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Held task"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := svc.Claim(ctx, task.ID, "owner"); err != nil {
		t.Fatalf("Claim by owner: %v", err)
	}

	_, err = svc.Release(ctx, task.ID, "intruder", "trying to steal")
	if err == nil {
		t.Fatal("Release of a held claim by a non-owner must be rejected")
	}
	if !errors.Is(err, model.ErrForbidden) {
		t.Errorf("expected ErrForbidden for non-owner release of held claim, got: %v", err)
	}

	// The legitimate owner can still release their own claim.
	released, err := svc.Release(ctx, task.ID, "owner", "owner releasing")
	if err != nil {
		t.Fatalf("Release by owner must succeed: %v", err)
	}
	if released.Status != model.TaskStatusTodo {
		t.Errorf("status after owner release = %q, want todo", released.Status)
	}
}
