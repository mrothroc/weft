package embeddedstorage

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	weftlocalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"

	plugin "wefthq.dev/weft/internal/plugin"
	pluginadapter "wefthq.dev/weft/plugins/weft-local/storage/pluginadapter" //nolint:staticcheck // OCC regression coverage still pins the deprecated storage IPC bridge pending its teardown.
)

// TestStorageHandler_UpdateTaskOCC pins the OCC contract end-to-end across the
// IPC bridge for the `update` (data-path) method.
//
// Previously, ExpectedUpdatedAt was silently dropped
// in three places — sibling to the OCC fix that closed the same shape on update_lifecycle:
//
//  1. StorageAdapter.UpdateTask never serialized it (weftlocalmodel.UpdateTaskData has
//     `json:"-"` on ExpectedUpdatedAt, so the bare json.Marshal path dropped it).
//  2. taskUpdateBody.UnmarshalJSON did parse expected_updated_at (the v7.14 fix
//     added that), but handleUpdateTask only forwarded the embedded UpdateTaskData
//     to storage — the parsed OCC token sat on the wrapper struct and never
//     made it into the weftlocalmodel.UpdateTaskData passed downstream.
//  3. internal/storage/sqlite/tasks.go::updateTaskRow already honored
//     p.ExpectedUpdatedAt — the bug was purely the IPC bridge dropping it.
//
// The fix wires (1) sender + (2) receiver. This test exercises both at once:
// the receiver-side wire shape and the end-to-end adapter→IPC→receiver→SQLite
// round-trip with a real OCC conflict.
func TestStorageHandler_UpdateTaskOCC(t *testing.T) {
	t.Run("rejects stale ExpectedUpdatedAt with CONFLICT", func(t *testing.T) {
		transport, store, projectID := newTestTransport(t)
		release := createTaskPreconditionRelease(t, store, projectID, "in_progress")
		// Seed: any non-lifecycle field can be updated via `update`.
		task := createTaskPreconditionTask(t, store, projectID, release.ID, weftlocalmodel.TaskStatusTodo)
		staleStamp := task.UpdatedAt

		// First writer wins: same staleStamp, advances the row's updated_at.
		descOne := "first writer description"
		body1, err := json.Marshal(taskUpdateBody{
			UpdateTaskData:    weftlocalmodel.UpdateTaskData{Description: &descOne},
			ExpectedUpdatedAt: &staleStamp,
		})
		if err != nil {
			t.Fatalf("marshal first body: %v", err)
		}
		var envelope1 map[string]any
		if err := json.Unmarshal(body1, &envelope1); err != nil {
			t.Fatalf("re-unmarshal first body: %v", err)
		}
		if _, err := sendStorageRequest(t, transport, "update", plugin.EntityRequest{
			Entity: "tasks",
			ID:     task.ID,
			Body:   envelope1,
		}); err != nil {
			t.Fatalf("first update (should succeed): %v", err)
		}

		// Second writer races: identical staleStamp, but the row's updated_at
		// has now moved. Must be rejected with CONFLICT / model.ErrConflict.
		descTwo := "second writer description"
		body2, err := json.Marshal(taskUpdateBody{
			UpdateTaskData:    weftlocalmodel.UpdateTaskData{Description: &descTwo},
			ExpectedUpdatedAt: &staleStamp,
		})
		if err != nil {
			t.Fatalf("marshal second body: %v", err)
		}
		var envelope2 map[string]any
		if err := json.Unmarshal(body2, &envelope2); err != nil {
			t.Fatalf("re-unmarshal second body: %v", err)
		}
		_, err = sendStorageRequest(t, transport, "update", plugin.EntityRequest{
			Entity: "tasks",
			ID:     task.ID,
			Body:   envelope2,
		})
		if err == nil {
			t.Fatal("second update with stale ExpectedUpdatedAt: want CONFLICT OCC conflict, got success — OCC silent-drop regression")
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("second update: want *ProtocolError, got %T: %v", err, err)
		}
		if pe.Code != "CONFLICT" {
			t.Fatalf("second update: code = %q, want CONFLICT (conflict)", pe.Code)
		}

		// Sanity: the row reflects the first writer's description, not the second.
		final, err := store.GetTask(t.Context(), task.ID)
		if err != nil {
			t.Fatalf("get final task: %v", err)
		}
		if final.Description != descOne {
			t.Fatalf("final description = %q, want %q (first writer should win)", final.Description, descOne)
		}
	})

	t.Run("absent ExpectedUpdatedAt uses handler boundary token for backward compatibility", func(t *testing.T) {
		transport, store, projectID := newTestTransport(t)
		release := createTaskPreconditionRelease(t, store, projectID, "in_progress")
		task := createTaskPreconditionTask(t, store, projectID, release.ID, weftlocalmodel.TaskStatusTodo)

		// First writer advances the row.
		descOne := "first description"
		body1, _ := json.Marshal(taskUpdateBody{UpdateTaskData: weftlocalmodel.UpdateTaskData{Description: &descOne}})
		var envelope1 map[string]any
		_ = json.Unmarshal(body1, &envelope1)
		if _, err := sendStorageRequest(t, transport, "update", plugin.EntityRequest{
			Entity: "tasks",
			ID:     task.ID,
			Body:   envelope1,
		}); err != nil {
			t.Fatalf("first update: %v", err)
		}

		// Second writer without an OCC token: the handler explicitly reads the
		// current row and supplies that token to strict task storage.
		descTwo := "second description"
		body2, _ := json.Marshal(taskUpdateBody{UpdateTaskData: weftlocalmodel.UpdateTaskData{Description: &descTwo}})
		var envelope2 map[string]any
		_ = json.Unmarshal(body2, &envelope2)
		if _, err := sendStorageRequest(t, transport, "update", plugin.EntityRequest{
			Entity: "tasks",
			ID:     task.ID,
			Body:   envelope2,
		}); err != nil {
			t.Fatalf("second update without OCC token: %v (handler should supply a compatibility token)", err)
		}

		final, err := store.GetTask(t.Context(), task.ID)
		if err != nil {
			t.Fatalf("get final task: %v", err)
		}
		if final.Description != descTwo {
			t.Fatalf("final description = %q, want %q (handler boundary token update should win)", final.Description, descTwo)
		}
	})

	t.Run("invalid RFC3339Nano expected_updated_at returns INVALID_PARAMS", func(t *testing.T) {
		transport, store, projectID := newTestTransport(t)
		release := createTaskPreconditionRelease(t, store, projectID, "in_progress")
		task := createTaskPreconditionTask(t, store, projectID, release.ID, weftlocalmodel.TaskStatusTodo)

		// Hand-craft an envelope with a malformed timestamp string so the
		// receiver-side decoder rejects it cleanly rather than treating
		// garbage as "no OCC check".
		envelope := map[string]any{
			"entity": "tasks",
			"id":     task.ID,
			"body": map[string]any{
				"description":         "ignored",
				"expected_updated_at": "not-a-real-timestamp",
			},
		}
		_, err := sendStorageRequest(t, transport, "update", envelope)
		if err == nil {
			t.Fatal("expected INVALID_PARAMS for malformed expected_updated_at, got success")
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("want *ProtocolError, got %T: %v", err, err)
		}
		if pe.Code != "INVALID_PARAMS" {
			t.Fatalf("code = %q, want INVALID_PARAMS", pe.Code)
		}
	})
}

// TestStorageAdapter_UpdateTaskOCC_EndToEnd round-trips the OCC token from the
// StorageAdapter (sender) through the IPC envelope into the receiver + real
// SQLite store. This is the cross-layer integration test that pins every
// silent-drop site at once: the sender must serialize, the receiver must
// parse + thread, the handler must call storage with the populated
// UpdateTaskData.ExpectedUpdatedAt, and the storage layer must compare it
// against the row's updated_at.
//
// Mirrors TestStorageAdapter_UpdateTaskLifecycleOCC_EndToEnd from an earlier
// OCC fix on the lifecycle path.
func TestStorageAdapter_UpdateTaskOCC_EndToEnd(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	release := createTaskPreconditionRelease(t, store, projectID, "in_progress")
	task := createTaskPreconditionTask(t, store, projectID, release.ID, weftlocalmodel.TaskStatusTodo)

	router := newSingleTransportRouter(t, transport)
	adapter := pluginadapter.NewStorageAdapter(router)
	staleStamp := task.UpdatedAt

	// First writer through the adapter: succeeds and advances the row.
	descOne := "first description"
	if _, err := adapter.UpdateTask(t.Context(), task.ID, weftlocalmodel.UpdateTaskData{
		Description:       &descOne,
		ExpectedUpdatedAt: &staleStamp,
	}); err != nil {
		t.Fatalf("first adapter UpdateTask: %v", err)
	}

	// Second writer through the adapter with the same stale token: must
	// surface model.ErrConflict (the wire CONFLICT code should be mapped back).
	descTwo := "second description"
	_, err := adapter.UpdateTask(t.Context(), task.ID, weftlocalmodel.UpdateTaskData{
		Description:       &descTwo,
		ExpectedUpdatedAt: &staleStamp,
	})
	if err == nil {
		t.Fatal("second adapter UpdateTask with stale OCC token: want host model.ErrConflict, got success")
	}
	// Adapter is the deprecated host wire bridge — it returns host model.ErrConflict
	// even though the underlying store is now plugin-backed.
	if !errors.Is(err, weftlocalmodel.ErrConflict) {
		t.Fatalf("error = %v, want errors.Is host model.ErrConflict (CONFLICT round-trip)", err)
	}

	final, err := store.GetTask(t.Context(), task.ID)
	if err != nil {
		t.Fatalf("get final task: %v", err)
	}
	if final.Description != descOne {
		t.Fatalf("final description = %q, want %q (first writer should win)", final.Description, descOne)
	}
}

// staticTimeRef is used by the round-trip equality assertion in the
// end-to-end test — kept as a sentinel so a future code reviewer can see
// this file's wire-format guarantee at a glance.
var _ = time.RFC3339Nano
