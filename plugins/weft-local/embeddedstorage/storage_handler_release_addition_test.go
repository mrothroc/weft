package embeddedstorage

import (
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestLegacyStorageReleaseAdditionRefusesActiveMembership(t *testing.T) {
	transport, store, project := newTestTransport(t)
	ctx := t.Context()
	active, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project, Name: "Active", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project, Title: "Existing"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		req  plugin.EntityRequest
	}{
		{"create", plugin.EntityRequest{Entity: "tasks", Body: model.CreateTask{ProjectID: project, ReleaseID: active.ID, Title: "New"}}},
		{"update", plugin.EntityRequest{Entity: "tasks", ID: task.ID, Body: model.UpdateTaskData{ReleaseID: &active.ID}}},
	} {
		refusal := sendStorageErrAsProtocolError(t, transport, tc.name, tc.req)
		if refusal.Code != "INVALID_PARAMS" || refusal.Details["error_kind"] != "release_addition_requires_task_command" {
			t.Fatalf("%s = %+v", tc.name, refusal)
		}
	}
	args := taskBatchUpdateRequest{Entity: "tasks", Filter: model.BatchTaskFilter{IDs: []string{task.ID}},
		Update: model.BatchTaskUpdate{ReleaseID: &active.ID}}
	refusal := sendStorageErrAsProtocolError(t, transport, "batch_update", args)
	if refusal.Code != "INVALID_PARAMS" || refusal.Details["error_kind"] != "release_addition_requires_task_command" {
		t.Fatalf("ID-filtered batch = %+v", refusal)
	}
	rows, err := store.ListTasks(ctx, storage.TaskFilter{ProjectID: project})
	if err != nil || len(rows) != 1 || rows[0].ReleaseID != "" || !rows[0].UpdatedAt.Equal(task.UpdatedAt) {
		t.Fatalf("legacy refusal changed tasks: %+v, %v", rows, err)
	}
}
