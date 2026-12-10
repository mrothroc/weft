package pluginserver

import (
	"context"
	"encoding/json"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// TestDaemonLifecycle_PauseLeavesQueueRowAlone pins the OPT-IN boundary of the
// atomic escalation pause. Only the worker backend's task service receives the
// escalation-pause store, because only the worker ends a queue lease when it
// escalates. The daemon lifecycle backend pauses the SAME task type on behalf of
// an interactive operator, and its pauses must NOT terminalize queue rows: a
// pause is not evidence that the queue row's payload is finished, and failing
// the row here would cancel work the row still legitimately represents.
//
// This is a mutation guard, not a formality: hoisting the option into a shared
// constructor would make this test fail while every other test stayed green.
func TestDaemonLifecycle_PauseLeavesQueueRowAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, root := newEscalateCrashStore(t)
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatalf("construct plugin: %v", err)
	}
	lifecycle, err := newDaemonLifecycleBackend(plugin)
	if err != nil {
		t.Fatalf("construct lifecycle backend: %v", err)
	}

	project, err := service.NewProjectService(store).Create(ctx, model.CreateProject{Name: "lifecycle pause project"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	task, err := lifecycle.taskSvc.Create(ctx, model.CreateTask{
		ProjectID: project.ID,
		Title:     "paused by an operator",
		Status:    string(model.TaskStatusTodo),
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := lifecycle.taskSvc.Claim(ctx, task.ID, "operator"); err != nil {
		t.Fatalf("claim task: %v", err)
	}

	// A live leaser row for this task, as a worker-run dispatch would have.
	leaser := sqlite.NewSQLiteTaskLeaser(store.DB(), "some-other-worker", []string{"codex", "engine"})
	if err := leaser.Enqueue(ctx, sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:     task.ID,
		RawPayload: json.RawMessage(`{"prompt":"operator-paused work","required_engine":"engine"}`),
	}); err != nil {
		t.Fatalf("enqueue task: %v", err)
	}
	if _, err := leaser.LeaseTask(ctx); err != nil {
		t.Fatalf("lease task: %v", err)
	}

	if _, err := lifecycle.taskSvc.PauseTask(ctx, task.ID, service.TaskPauseCommand{Reason: "daemon escalated task", Force: true}); err != nil {
		t.Fatalf("lifecycle pause: %v", err)
	}

	after, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("get task after pause: %v", err)
	}
	if after.Status != model.TaskStatusEscalated {
		t.Fatalf("task status = %q, want %q", after.Status, model.TaskStatusEscalated)
	}
	assertEscalateCrashQueueStatus(t, store, task.ID, "leased")
}
