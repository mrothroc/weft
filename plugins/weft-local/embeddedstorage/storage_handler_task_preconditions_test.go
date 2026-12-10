package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	plugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestStorageHandler_TaskReleaseInProgressPrecondition(t *testing.T) {
	t.Run("blocks claimed to in_progress while release is planned", func(t *testing.T) {
		transport, store, projectID := newTestTransport(t)
		release := createTaskPreconditionRelease(t, store, projectID, "in_progress")
		task := createTaskPreconditionTask(t, store, projectID, release.ID, model.TaskStatusClaimed)
		planned := "planned"
		if _, err := store.UpdateRelease(t.Context(), release.ID, model.UpdateRelease{Status: &planned}); err != nil {
			t.Fatal(err)
		}

		err := updateTaskStatusForPreconditionTest(t, transport, task.ID, model.TaskStatusInProgress)
		if err == nil {
			t.Fatal("expected generic lifecycle field rejection")
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("expected ProtocolError, got %T: %v", err, err)
		}
		if pe.Code != "INVALID_PARAMS" {
			t.Fatalf("code = %q, want INVALID_PARAMS", pe.Code)
		}
		if !strings.Contains(pe.Message, "update_lifecycle") {
			t.Fatalf("message %q does not direct caller to update_lifecycle", pe.Message)
		}

		unchanged, err := store.GetTask(t.Context(), task.ID)
		if err != nil {
			t.Fatalf("get unchanged task: %v", err)
		}
		if unchanged.Status != model.TaskStatusClaimed {
			t.Fatalf("status = %q, want claimed", unchanged.Status)
		}
	})

	t.Run("allows claimed to in_progress when release is in_progress", func(t *testing.T) {
		transport, store, projectID := newTestTransport(t)
		release := createTaskPreconditionRelease(t, store, projectID, "in_progress")
		task := createTaskPreconditionTask(t, store, projectID, release.ID, model.TaskStatusClaimed)

		if err := updateTaskLifecycleStatusForPreconditionTest(t, transport, task.ID, model.TaskStatusInProgress); err != nil {
			t.Fatalf("update task status: %v", err)
		}
	})

	t.Run("allows orphan claimed to in_progress", func(t *testing.T) {
		transport, store, projectID := newTestTransport(t)
		task := createTaskPreconditionTask(t, store, projectID, "", model.TaskStatusClaimed)

		if err := updateTaskLifecycleStatusForPreconditionTest(t, transport, task.ID, model.TaskStatusInProgress); err != nil {
			t.Fatalf("update orphan task status: %v", err)
		}
	})

	t.Run("design-stage transitions are unaffected", func(t *testing.T) {
		transport, store, projectID := newTestTransport(t)
		release := createTaskPreconditionRelease(t, store, projectID, "planned")
		task := createTaskPreconditionTask(t, store, projectID, release.ID, model.TaskStatusTodo)

		for _, status := range []model.TaskStatus{model.TaskStatusNeedsDesign, model.TaskStatusDesignReady, model.TaskStatusReadyForImplementation} {
			if err := updateTaskLifecycleStatusForPreconditionTest(t, transport, task.ID, status); err != nil {
				t.Fatalf("update task status to %s: %v", status, err)
			}
		}
	})

	t.Run("claim refused until release is in progress", func(t *testing.T) {
		_, store, projectID := newTestTransport(t)
		release := createTaskPreconditionRelease(t, store, projectID, "planned")
		task := createTaskPreconditionTask(t, store, projectID, release.ID, model.TaskStatusTodo)

		lifecycleStore, ok := store.(storage.TaskLifecycleStore)
		if !ok {
			t.Fatal("store does not implement TaskLifecycleStore")
		}
		if _, err := lifecycleStore.ClaimTaskLifecycle(t.Context(), task.ID, "precondition-agent", &task.UpdatedAt); !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "pass plan_review and flip to in_progress") {
			t.Fatalf("planned claim: %v", err)
		}
		active := "in_progress"
		if _, err := store.UpdateRelease(t.Context(), release.ID, model.UpdateRelease{Status: &active}); err != nil {
			t.Fatal(err)
		}
		if _, err := lifecycleStore.ClaimTaskLifecycle(t.Context(), task.ID, "precondition-agent", &task.UpdatedAt); err != nil {
			t.Fatalf("claim task: %v", err)
		}
	})
}

func createTaskPreconditionRelease(t *testing.T, store interface {
	CreateRelease(context.Context, model.CreateRelease) (*model.Release, error)
}, projectID, status string) *model.Release {
	t.Helper()
	release, err := store.CreateRelease(t.Context(), model.CreateRelease{
		ProjectID: projectID,
		Name:      "precondition-test",
		Status:    status,
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	return release
}

func createTaskPreconditionTask(t *testing.T, store interface {
	CreateTask(context.Context, model.CreateTask) (*model.Task, error)
}, projectID, releaseID string, status model.TaskStatus) *model.Task {
	t.Helper()
	task, err := store.CreateTask(t.Context(), model.CreateTask{
		ProjectID: projectID,
		ReleaseID: releaseID,
		Title:     "precondition task",
		Status:    string(model.TaskStatusTodo),
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if status == model.TaskStatusClaimed {
		lifecycleStore, ok := store.(storage.TaskLifecycleStore)
		if !ok {
			t.Fatal("store does not implement TaskLifecycleStore")
		}
		task, err = lifecycleStore.ClaimTaskLifecycle(t.Context(), task.ID, "precondition-agent", &task.UpdatedAt)
		if err != nil {
			t.Fatalf("claim task: %v", err)
		}
	} else if status != model.TaskStatusTodo {
		lifecycleStore, ok := store.(storage.TaskLifecycleStore)
		if !ok {
			t.Fatal("store does not implement TaskLifecycleStore")
		}
		task, err = lifecycleStore.UpdateTaskLifecycle(t.Context(), task.ID, handlerTaskLifecycleUpdate{
			status:            &status,
			expectedUpdatedAt: &task.UpdatedAt,
		})
		if err != nil {
			t.Fatalf("update task status to %s: %v", status, err)
		}
	}
	return task
}

func updateTaskStatusForPreconditionTest(t *testing.T, transport *EmbeddedTransport, taskID string, status model.TaskStatus) error {
	t.Helper()
	_, err := sendStorageRequest(t, transport, "update", plugin.EntityRequest{
		Entity: "tasks",
		ID:     taskID,
		Body:   taskUpdateBody{Status: &status},
	})
	if err != nil {
		return err
	}

	var got model.Task
	result, err := sendStorageRequest(t, transport, "get", plugin.EntityRequest{
		Entity: "tasks",
		ID:     taskID,
	})
	if err != nil {
		return err
	}
	if err := json.Unmarshal(result, &got); err != nil {
		t.Fatalf("unmarshal task: %v", err)
	}
	if got.Status != status {
		t.Fatalf("status = %q, want %q", got.Status, status)
	}
	return nil
}

func updateTaskLifecycleStatusForPreconditionTest(t *testing.T, transport *EmbeddedTransport, taskID string, status model.TaskStatus) error {
	t.Helper()
	currentRaw, err := sendStorageRequest(t, transport, "get", plugin.EntityRequest{
		Entity: "tasks",
		ID:     taskID,
	})
	if err != nil {
		return err
	}
	var current model.Task
	if err := json.Unmarshal(currentRaw, &current); err != nil {
		t.Fatalf("unmarshal current task: %v", err)
	}
	_, err = sendStorageRequest(t, transport, "update_lifecycle", plugin.EntityRequest{
		Entity: "tasks",
		ID:     taskID,
		Body: taskUpdateBody{
			Status:            &status,
			ExpectedUpdatedAt: &current.UpdatedAt,
		},
	})
	if err != nil {
		return err
	}

	var got model.Task
	result, err := sendStorageRequest(t, transport, "get", plugin.EntityRequest{
		Entity: "tasks",
		ID:     taskID,
	})
	if err != nil {
		return err
	}
	if err := json.Unmarshal(result, &got); err != nil {
		t.Fatalf("unmarshal task: %v", err)
	}
	if got.Status != status {
		t.Fatalf("status = %q, want %q", got.Status, status)
	}
	return nil
}
