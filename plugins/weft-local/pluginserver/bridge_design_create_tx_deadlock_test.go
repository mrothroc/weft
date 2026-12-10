package pluginserver

import (
	"context"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

// TestDesignCreateInTxDoesNotDeadlock pins that DesignService.Create keeps every
// read of its transaction on the transaction's store.
//
// The daemon bridges compose a root-scoped TaskService (newRootTaskService) and
// hand it to DesignService as a bare TaskLifecyclePort. When Create opened a
// transaction and bound that port with InTransaction alone, the port's
// precondition evaluator stayed bound to the root store; the evaluator's read
// then waited forever on the single connection the transaction already held.
// The timeout turns that hang into a fast failure.
func TestDesignCreateInTxDoesNotDeadlock(t *testing.T) {
	store, root := newEscalateCrashStore(t)
	tasks := newRootTaskService(store, root)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "design tx deadlock"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := tasks.Create(ctx, model.CreateTask{
		ProjectID:   project.ID,
		Title:       "design tx deadlock",
		Status:      string(model.TaskStatusNeedsDesign),
		NeedsDesign: true,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	designs := service.NewDesignService(store, service.WithTaskLifecyclePort(tasks))

	done := make(chan error, 1)
	go func() {
		_, err := designs.Create(ctx, model.CreateDesign{
			TaskID:  task.ID,
			Content: "design tx deadlock",
			Author:  "design-author",
		})
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("DesignService.Create: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("DesignService.Create deadlocked on the transaction's single connection: %v", ctx.Err())
	}
}
