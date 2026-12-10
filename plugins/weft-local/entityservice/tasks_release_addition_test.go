package entityservice

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

func TestEntityTaskReleaseAdditionApprovalAndVersion(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := t.Context()
	project := seedProject(t, store)
	active, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project, Name: "Active", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	create := entity.CreateOp{Kind: KindTask, Data: map[string]any{"project_id": project, "release_id": active.ID, "title": "New"}}
	_, err = p.Create(ctx, create)
	var refusal *taskpolicy.ReleaseAdditionError
	if !errors.As(err, &refusal) || refusal.Kind != taskpolicy.ReleaseAdditionRequired {
		t.Fatalf("entity create refusal = %v", err)
	}
	create.Data["release_addition_approved_by"], create.Data["release_addition_reason"] = "operator", "scope"
	created, err := p.Create(ctx, create)
	if err != nil || created.Data["release_id"] != active.ID {
		t.Fatalf("entity create = %+v, %v", created, err)
	}
	task, err := p.Create(ctx, entity.CreateOp{Kind: KindTask, Data: map[string]any{"project_id": project, "title": "Before"}})
	if err != nil {
		t.Fatal(err)
	}
	update := entity.UpdateOp{Ref: task.Ref, IfMatchVersion: task.Version, Data: map[string]any{
		"release_id": active.ID, "release_addition_approved_by": "operator", "release_addition_reason": "move",
	}}
	if _, err := p.Update(ctx, update); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Update(ctx, update); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("stale entity move = %v", err)
	}
	for _, id := range []string{created.Ref.ID, task.Ref.ID} {
		rows, err := store.ListTaskStatusHistory(ctx, storage.StatusLogFilter{TaskID: id})
		if err != nil || len(rows) != 1 || rows[0].ActionAudit == nil || rows[0].ActionAudit.Event != "release_addition_approved" {
			t.Fatalf("entity task %s history = %+v, %v", id, rows, err)
		}
	}
}
