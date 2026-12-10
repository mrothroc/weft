package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// TestDaemonWorker_BlockedTaskSurvivesUntilUnblock is the end-to-end form of the
// strand guard, driven entirely through the real service: a task is enqueued at
// todo, then blocked through TaskService.Block, then unblocked through
// TaskService.Transition back to todo. Neither write enqueues anything, so the
// queue row created at the start is the only row this task will ever have, and
// the task must still be leased exactly once after the unblock.
func TestDaemonWorker_BlockedTaskSurvivesUntilUnblock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, root := newEscalateCrashStore(t)
	b := newEscalateCrashBackend(t, store, root)

	proj, err := service.NewProjectService(store).Create(ctx, model.CreateProject{Name: "blocked project"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	task, err := b.ownerTaskSvc().Create(ctx, model.CreateTask{
		ProjectID: proj.ID,
		Title:     "enqueued then blocked",
		Status:    string(model.TaskStatusTodo),
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if err := b.ownerLeaser().Enqueue(ctx, sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:     task.ID,
		RawPayload: json.RawMessage(`{"prompt":"blocked work","required_engine":"engine"}`),
	}); err != nil {
		t.Fatalf("enqueue task: %v", err)
	}

	// Blocked before its first lease, through the real service transition.
	if _, err := b.ownerTaskSvc().BlockTask(ctx, task.ID, service.TaskClaimClearIntent{Reason: "waiting on a dependency"}); err != nil {
		t.Fatalf("block task: %v", err)
	}

	// A lease attempt while blocked must not hand the row out, and must not
	// destroy it either: nothing re-enqueues on the unblock below.
	if _, err := b.ownerLeaser().LeaseTask(ctx); !errors.Is(err, sqlite.ErrQueueEmpty) {
		t.Fatalf("LeaseTask while blocked error = %v, want ErrQueueEmpty", err)
	}
	if got := queueStatusForTask(t, store, task.ID); got != "pending" {
		t.Fatalf("blocked row status = %q, want %q — the row was terminalized and the unblock cannot revive it", got, "pending")
	}

	// The unblock is a plain status transition; it enqueues nothing.
	if _, err := b.ownerTaskSvc().TransitionTask(ctx, task.ID, service.TaskTransitionCommand{Status: model.TaskStatusTodo, Reason: "dependency cleared"}); err != nil {
		t.Fatalf("unblock task: %v", err)
	}

	lease, err := b.ownerLeaser().LeaseTask(ctx)
	if err != nil {
		t.Fatalf("LeaseTask after unblock: %v", err)
	}
	if lease.TaskID != task.ID {
		t.Fatalf("LeaseTask handed out %q, want the unblocked task %q", lease.TaskID, task.ID)
	}

	// Exactly once: the row is now a live lease, so a second attempt finds
	// nothing, and no second row was ever created for this task.
	if _, err := b.ownerLeaser().LeaseTask(ctx); !errors.Is(err, sqlite.ErrQueueEmpty) {
		t.Fatalf("second LeaseTask error = %v, want ErrQueueEmpty", err)
	}
	var rows int
	if err := store.DB().QueryRow(`SELECT count(*) FROM task_queue WHERE task_id = ?`, task.ID).Scan(&rows); err != nil {
		t.Fatalf("count queue rows: %v", err)
	}
	if rows != 1 {
		t.Fatalf("queue rows for the task = %d, want exactly 1", rows)
	}
}

func queueStatusForTask(t *testing.T, store *sqlite.SQLiteStore, taskID string) string {
	t.Helper()
	var status string
	if err := store.DB().QueryRow(`SELECT status FROM task_queue WHERE task_id = ?`, taskID).Scan(&status); err != nil {
		t.Fatalf("read queue status for %s: %v", taskID, err)
	}
	return status
}
