package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	plugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginadapter "wefthq.dev/weft/plugins/weft-local/storage/pluginadapter" //nolint:staticcheck // regression test pins the deprecated storage IPC bridge until it is removed
)

func TestStorageHandler_UpdateDesignOCC(t *testing.T) {
	t.Run("rejects stale ExpectedUpdatedAt with CONFLICT", func(t *testing.T) {
		transport, store, projectID := newTestTransport(t)
		design := createDesignPreconditionDesign(t, store, projectID)
		staleStamp := design.UpdatedAt

		contentOne := "first writer design"
		body1, err := json.Marshal(designUpdateBody{
			UpdateDesign:      model.UpdateDesign{Content: &contentOne},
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
			Entity: "designs",
			ID:     design.ID,
			Body:   envelope1,
		}); err != nil {
			t.Fatalf("first update: %v", err)
		}

		contentTwo := "second writer design"
		body2, err := json.Marshal(designUpdateBody{
			UpdateDesign:      model.UpdateDesign{Content: &contentTwo},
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
			Entity: "designs",
			ID:     design.ID,
			Body:   envelope2,
		})
		if err == nil {
			t.Fatal("second update with stale ExpectedUpdatedAt: want CONFLICT OCC conflict, got success")
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("second update: want *ProtocolError, got %T: %v", err, err)
		}
		if pe.Code != "CONFLICT" {
			t.Fatalf("second update: code = %q, want CONFLICT", pe.Code)
		}

		final, err := store.GetDesign(t.Context(), design.ID)
		if err != nil {
			t.Fatalf("get final design: %v", err)
		}
		if final.Content != contentOne {
			t.Fatalf("final content = %q, want %q", final.Content, contentOne)
		}
	})

	t.Run("absent ExpectedUpdatedAt skips OCC", func(t *testing.T) {
		transport, store, projectID := newTestTransport(t)
		design := createDesignPreconditionDesign(t, store, projectID)

		contentOne := "first no-token design"
		body1, _ := json.Marshal(designUpdateBody{UpdateDesign: model.UpdateDesign{Content: &contentOne}})
		var envelope1 map[string]any
		_ = json.Unmarshal(body1, &envelope1)
		if _, err := sendStorageRequest(t, transport, "update", plugin.EntityRequest{
			Entity: "designs",
			ID:     design.ID,
			Body:   envelope1,
		}); err != nil {
			t.Fatalf("first update: %v", err)
		}

		contentTwo := "second no-token design"
		body2, _ := json.Marshal(designUpdateBody{UpdateDesign: model.UpdateDesign{Content: &contentTwo}})
		var envelope2 map[string]any
		_ = json.Unmarshal(body2, &envelope2)
		if _, err := sendStorageRequest(t, transport, "update", plugin.EntityRequest{
			Entity: "designs",
			ID:     design.ID,
			Body:   envelope2,
		}); err != nil {
			t.Fatalf("second update without OCC token: %v", err)
		}

		final, err := store.GetDesign(t.Context(), design.ID)
		if err != nil {
			t.Fatalf("get final design: %v", err)
		}
		if final.Content != contentTwo {
			t.Fatalf("final content = %q, want %q", final.Content, contentTwo)
		}
	})
}

func TestStorageAdapter_UpdateDesignOCC_EndToEnd(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	design := createDesignPreconditionDesign(t, store, projectID)

	router := newSingleTransportRouter(t, transport)
	adapter := pluginadapter.NewStorageAdapter(router)
	staleStamp := design.UpdatedAt

	contentOne := "first adapter design"
	if _, err := adapter.UpdateDesign(t.Context(), design.ID, model.UpdateDesign{
		Content:           &contentOne,
		ExpectedUpdatedAt: &staleStamp,
	}); err != nil {
		t.Fatalf("first adapter UpdateDesign: %v", err)
	}

	contentTwo := "second adapter design"
	_, err := adapter.UpdateDesign(t.Context(), design.ID, model.UpdateDesign{
		Content:           &contentTwo,
		ExpectedUpdatedAt: &staleStamp,
	})
	if err == nil {
		t.Fatal("second adapter UpdateDesign with stale OCC token: want model.ErrConflict, got success")
	}
	if !errors.Is(err, model.ErrConflict) {
		t.Fatalf("error = %v, want errors.Is model.ErrConflict", err)
	}

	final, err := store.GetDesign(t.Context(), design.ID)
	if err != nil {
		t.Fatalf("get final design: %v", err)
	}
	if final.Content != contentOne {
		t.Fatalf("final content = %q, want %q", final.Content, contentOne)
	}
}

func createDesignPreconditionDesign(t *testing.T, store interface {
	CreateTask(context.Context, model.CreateTask) (*model.Task, error)
	CreateDesign(context.Context, model.CreateDesign) (*model.Design, error)
}, projectID string) *model.Design {
	t.Helper()
	task, err := store.CreateTask(t.Context(), model.CreateTask{
		ProjectID: projectID,
		Title:     "design precondition task",
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	design, err := store.CreateDesign(t.Context(), model.CreateDesign{
		TaskID:  task.ID,
		Content: "initial design",
	})
	if err != nil {
		t.Fatalf("create design: %v", err)
	}
	return design
}
