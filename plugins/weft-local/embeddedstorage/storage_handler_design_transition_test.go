package embeddedstorage

import (
	"context"
	"errors"
	"testing"

	plugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// approvalLookupFails refuses the by-task design lookup, the read the storage
// path's old evidence builder made before every status change.
type approvalLookupFails struct{ storage.Store }

var errApprovalLookup = errors.New("approval evidence must not be read for an ungated edge")

func (approvalLookupFails) GetDesignByTaskID(context.Context, string) (*model.Design, error) {
	return nil, errApprovalLookup
}

func newDraftDesign(t *testing.T, store storage.Store, projectID string) *model.Design {
	t.Helper()
	ctx := context.Background()
	task, err := service.NewTaskService(service.DepsFromFullStore(store)).Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Design transition", NeedsDesign: true})
	if err != nil {
		t.Fatal(err)
	}
	design, err := store.CreateDesign(ctx, model.CreateDesign{TaskID: task.ID, Content: "<problem_analysis>context</problem_analysis>", Author: "author"})
	if err != nil {
		t.Fatal(err)
	}
	return design
}

// The design lifecycle binds a gate only to draft -> approved, which the
// generic update refuses outright. Every edge the update can reach is
// ungated, so it must not depend on approval evidence being readable.
func TestDesignTransitionSkipsApprovalEvidenceOnUngatedEdge(t *testing.T) {
	_, store, projectID := newTestTransport(t)
	design := newDraftDesign(t, store, projectID)
	if err := runDesignTransition(context.Background(), approvalLookupFails{store}, design, string(model.DesignStatusRejected)); err != nil {
		t.Fatalf("draft -> rejected has no bound gate and must be accepted without approval evidence: %v", err)
	}
}

// Characterisation of the storage update path across the refactor: the
// reachable edges are accepted and persisted.
func TestStorageHandler_Design_UngatedStatusEdges(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	design := newDraftDesign(t, store, projectID)
	for _, status := range []string{string(model.DesignStatusRejected), string(model.DesignStatusDraft)} {
		status := status
		sendStorage(t, transport, "update", plugin.EntityRequest{Entity: "designs", ID: design.ID, Body: model.UpdateDesign{Status: &status}})
		got, err := store.GetDesign(context.Background(), design.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != status {
			t.Fatalf("status = %q, want %q", got.Status, status)
		}
	}
}
