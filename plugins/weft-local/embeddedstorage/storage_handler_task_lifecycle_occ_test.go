package embeddedstorage

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	weftlocalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"

	plugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	pluginadapter "wefthq.dev/weft/plugins/weft-local/storage/pluginadapter" //nolint:staticcheck // OCC regression coverage still pins the deprecated storage IPC bridge during its teardown.
)

// TestStorageHandler_UpdateTaskLifecycleOCC pins the OCC contract end-to-end
// across the IPC bridge for the update_lifecycle method.
//
// Previously, ExpectedUpdatedAt was silently dropped
// in three places:
//  1. StorageAdapter.UpdateTaskLifecycle never serialized it into the body.
//  2. taskUpdateBody never parsed expected_updated_at out of the wire payload.
//  3. handlerTaskLifecycleUpdate.ExpectedUpdatedAt() returned nil unconditionally.
//
// The fix wires all three. This test exercises the on-wire shape directly by
// posting a JSON envelope to the receiver and asserts model.ErrConflict
// propagates back when the OCC token is stale.
func TestStorageHandler_UpdateTaskLifecycleOCC(t *testing.T) {
	t.Run("rejects stale ExpectedUpdatedAt with CONFLICT", func(t *testing.T) {
		transport, store, projectID := newTestTransport(t)
		release := createTaskPreconditionRelease(t, store, projectID, "in_progress")
		// Seed: task in `claimed` so we can transition to `in_progress`.
		task := createTaskPreconditionTask(t, store, projectID, release.ID, weftlocalmodel.TaskStatusClaimed)
		staleStamp := task.UpdatedAt

		// First writer wins: same staleStamp, advances the row's updated_at.
		inProgress := weftlocalmodel.TaskStatusInProgress
		body1, err := json.Marshal(taskUpdateBody{Status: &inProgress, ExpectedUpdatedAt: &staleStamp})
		if err != nil {
			t.Fatalf("marshal first body: %v", err)
		}
		var envelope1 map[string]any
		if err := json.Unmarshal(body1, &envelope1); err != nil {
			t.Fatalf("re-unmarshal first body: %v", err)
		}
		if _, err := sendStorageRequest(t, transport, "update_lifecycle", plugin.EntityRequest{
			Entity: "tasks",
			ID:     task.ID,
			Body:   envelope1,
		}); err != nil {
			t.Fatalf("first update_lifecycle (should succeed): %v", err)
		}

		// Second writer races: identical staleStamp, but the row's updated_at
		// has now moved. Must be rejected with CONFLICT / model.ErrConflict.
		blocked := weftlocalmodel.TaskStatusBlocked
		body2, err := json.Marshal(taskUpdateBody{Status: &blocked, ExpectedUpdatedAt: &staleStamp})
		if err != nil {
			t.Fatalf("marshal second body: %v", err)
		}
		var envelope2 map[string]any
		if err := json.Unmarshal(body2, &envelope2); err != nil {
			t.Fatalf("re-unmarshal second body: %v", err)
		}
		_, err = sendStorageRequest(t, transport, "update_lifecycle", plugin.EntityRequest{
			Entity: "tasks",
			ID:     task.ID,
			Body:   envelope2,
		})
		if err == nil {
			t.Fatal("second update_lifecycle with stale ExpectedUpdatedAt: want CONFLICT OCC conflict, got success — OCC silent-drop regression")
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("second update_lifecycle: want *ProtocolError, got %T: %v", err, err)
		}
		if pe.Code != "CONFLICT" {
			t.Fatalf("second update_lifecycle: code = %q, want CONFLICT (conflict)", pe.Code)
		}

		// Sanity: the row reflects the first writer's status, not the second.
		final, err := store.GetTask(t.Context(), task.ID)
		if err != nil {
			t.Fatalf("get final task: %v", err)
		}
		if final.Status != weftlocalmodel.TaskStatusInProgress {
			t.Fatalf("final status = %q, want %q (first writer should win)", final.Status, weftlocalmodel.TaskStatusInProgress)
		}
	})

	t.Run("absent ExpectedUpdatedAt is rejected by strict task storage", func(t *testing.T) {
		transport, store, projectID := newTestTransport(t)
		release := createTaskPreconditionRelease(t, store, projectID, "in_progress")
		task := createTaskPreconditionTask(t, store, projectID, release.ID, weftlocalmodel.TaskStatusClaimed)

		inProgress := weftlocalmodel.TaskStatusInProgress
		body, _ := json.Marshal(taskUpdateBody{Status: &inProgress})
		var envelope map[string]any
		_ = json.Unmarshal(body, &envelope)
		_, err := sendStorageRequest(t, transport, "update_lifecycle", plugin.EntityRequest{
			Entity: "tasks",
			ID:     task.ID,
			Body:   envelope,
		})
		if err == nil {
			t.Fatal("update_lifecycle without ExpectedUpdatedAt: want INVALID_PARAMS, got success")
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("want *ProtocolError, got %T: %v", err, err)
		}
		if pe.Code != "INVALID_PARAMS" {
			t.Fatalf("code = %q, want INVALID_PARAMS", pe.Code)
		}

		final, err := store.GetTask(t.Context(), task.ID)
		if err != nil {
			t.Fatalf("get final task: %v", err)
		}
		if final.Status != weftlocalmodel.TaskStatusClaimed {
			t.Fatalf("final status = %q, want %q (tokenless lifecycle update must not mutate)", final.Status, weftlocalmodel.TaskStatusClaimed)
		}
	})

	t.Run("invalid RFC3339Nano expected_updated_at returns INVALID_PARAMS", func(t *testing.T) {
		transport, store, projectID := newTestTransport(t)
		release := createTaskPreconditionRelease(t, store, projectID, "in_progress")
		task := createTaskPreconditionTask(t, store, projectID, release.ID, weftlocalmodel.TaskStatusClaimed)

		// Hand-craft an envelope with a malformed timestamp string so the
		// receiver-side decoder rejects it cleanly rather than treating
		// garbage as "no OCC check".
		envelope := map[string]any{
			"entity": "tasks",
			"id":     task.ID,
			"body": map[string]any{
				"status":              string(weftlocalmodel.TaskStatusInProgress),
				"expected_updated_at": "not-a-real-timestamp",
			},
		}
		_, err := sendStorageRequest(t, transport, "update_lifecycle", envelope)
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

// TestStorageAdapter_UpdateTaskLifecycleOCC_EndToEnd round-trips the OCC token
// from the StorageAdapter (sender) through the IPC envelope into the receiver
// + real SQLite store. This is the cross-layer integration test that pins
// every silent-drop site at once: the sender must serialize, the receiver must
// parse, the handler must plumb it into the storage call, and the storage
// layer must compare it against the row's updated_at.
func TestStorageAdapter_UpdateTaskLifecycleOCC_EndToEnd(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	release := createTaskPreconditionRelease(t, store, projectID, "in_progress")
	task := createTaskPreconditionTask(t, store, projectID, release.ID, weftlocalmodel.TaskStatusClaimed)

	router := newSingleTransportRouter(t, transport)
	adapter := pluginadapter.NewStorageAdapter(router)
	staleStamp := task.UpdatedAt

	// First writer through the adapter: succeeds and advances the row.
	inProgress := weftlocalmodel.TaskStatusInProgress
	if _, err := adapter.UpdateTaskLifecycle(t.Context(), task.ID, &occTestPatch{status: &inProgress, expected: &staleStamp}); err != nil {
		t.Fatalf("first adapter UpdateTaskLifecycle: %v", err)
	}

	// Second writer through the adapter with the same stale token: must
	// surface model.ErrConflict (the wire CONFLICT code should be mapped back).
	blocked := weftlocalmodel.TaskStatusBlocked
	_, err := adapter.UpdateTaskLifecycle(t.Context(), task.ID, &occTestPatch{status: &blocked, expected: &staleStamp})
	if err == nil {
		t.Fatal("second adapter UpdateTaskLifecycle with stale OCC token: want host model.ErrConflict, got success")
	}
	// Adapter is the deprecated host wire bridge — it returns host model.ErrConflict
	// even though the underlying store is plugin-backed.
	if !errors.Is(err, weftlocalmodel.ErrConflict) {
		t.Fatalf("error = %v, want errors.Is host model.ErrConflict (CONFLICT round-trip)", err)
	}

	final, err := store.GetTask(t.Context(), task.ID)
	if err != nil {
		t.Fatalf("get final task: %v", err)
	}
	if final.Status != weftlocalmodel.TaskStatusInProgress {
		t.Fatalf("final status = %q, want %q", final.Status, weftlocalmodel.TaskStatusInProgress)
	}
}

// occTestPatch is a minimal storage.TaskLifecycleUpdate carrying just the
// OCC-relevant fields for the round-trip test.
type occTestPatch struct {
	status   *weftlocalmodel.TaskStatus
	expected *time.Time
}

func (p *occTestPatch) Status() *weftlocalmodel.TaskStatus { return p.status }
func (p *occTestPatch) ClaimedBy() *string                 { return nil }
func (p *occTestPatch) ClaimedAt() **time.Time             { return nil }
func (p *occTestPatch) CompletedAt() **time.Time           { return nil }
func (p *occTestPatch) AssignedTo() *string                { return nil }
func (p *occTestPatch) ExpectedUpdatedAt() *time.Time      { return p.expected }

// newSingleTransportRouter builds the minimal plugin.ComponentRouter wiring
// needed to drive StorageAdapter against an EmbeddedTransport — exactly
// equivalent to the production wiring path, just with a single registered
// plugin.
func newSingleTransportRouter(t *testing.T, transport *EmbeddedTransport) *plugin.ComponentRouter {
	t.Helper()
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("test-embedded-storage", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{
			Manifest: &plugin.Manifest{Name: "test-embedded-storage"},
			Source:   "user",
		},
		Transport:   transport,
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"storage": true},
	})
	return plugin.NewComponentRouter(pm)
}

// Compile-time check that occTestPatch satisfies the storage interface.
var _ storage.TaskLifecycleUpdate = (*occTestPatch)(nil)
