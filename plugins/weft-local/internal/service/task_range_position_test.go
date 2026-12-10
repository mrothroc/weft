package service

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestTaskRangePositionAcknowledgedEntry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	base, store := newPluginTestTaskService(t)
	project := createProjectForPluginTasks(t, store)
	row, err := base.Create(t.Context(), model.CreateTask{ProjectID: project, Title: "position"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = base.Claim(t.Context(), row.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	svc := NewTaskService(DepsFromFullStore(store), WithWorkflowStateDefinitions(NewWorkflowProcessDefinitionLookup(store, "")), WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { return nil }))
	if err = svc.EnterWorkflowState(t.Context(), row.ID, "owner", "", "in_progress"); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.LogProgress(t.Context(), row.ID, "owner", 40, `{"workflow_state":"invented"}`); err != nil {
		t.Fatal(err)
	}
	var position daemonproto.TaskRangePosition
	if err = store.WithTx(t.Context(), func(tx storage.Store) error {
		var e error
		position, e = svc.InTransaction(tx).ReadTaskRangePosition(t.Context(), tx, row.ID, "store")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if position.RecordedState == nil || *position.RecordedState != "in_progress" || position.ReceiptID == "" || position.Claimant != "owner" {
		t.Fatalf("not an acknowledged entry: %+v", position)
	}
	if err = store.WithTx(t.Context(), func(tx storage.Store) error {
		s := svc.InTransaction(tx)
		cmd := AdhocTaskCommand{ExpectedUpdatedAt: &position.UpdatedAt, RangePrecondition: &daemonproto.TaskRangePrecondition{Entry: "in_progress", Position: position}}
		if e := s.checkRangeReserve(t.Context(), tx, row.ID, "store", cmd); e != nil {
			return e
		}
		cmd.RangePrecondition.Position.ReceiptID = "stale"
		return s.checkRangeReserve(t.Context(), tx, row.ID, "store", cmd)
	}); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("stale receipt accepted: %v", err)
	}
}

func TestTaskRangeReserveReceiptAppendRace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	base, store := newPluginTestTaskService(t)
	project := createProjectForPluginTasks(t, store)
	row, err := base.Create(t.Context(), model.CreateTask{ProjectID: project, Title: "receipt append race"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = base.Claim(t.Context(), row.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	svc := NewTaskService(DepsFromFullStore(store), WithWorkflowStateDefinitions(NewWorkflowProcessDefinitionLookup(store, "")), WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { return nil }))
	if err = svc.EnterWorkflowState(t.Context(), row.ID, "owner", "", "in_progress"); err != nil {
		t.Fatal(err)
	}
	read := func() daemonproto.TaskRangePosition {
		t.Helper()
		var p daemonproto.TaskRangePosition
		if e := store.WithTx(t.Context(), func(tx storage.Store) error {
			var inner error
			p, inner = svc.InTransaction(tx).ReadTaskRangePosition(t.Context(), tx, row.ID, "store")
			return inner
		}); e != nil {
			t.Fatal(e)
		}
		return p
	}
	before := read()
	if err = svc.EnterWorkflowState(t.Context(), row.ID, "owner", "", "in_progress"); err != nil {
		t.Fatal(err)
	}
	after := read()
	if !before.UpdatedAt.Equal(after.UpdatedAt) || before.ReceiptID == after.ReceiptID {
		t.Fatal("fixture must append a new receipt without changing the task-row CAS token")
	}
	err = store.WithTx(t.Context(), func(tx storage.Store) error {
		return svc.InTransaction(tx).checkRangeReserve(t.Context(), tx, row.ID, "store", AdhocTaskCommand{ExpectedUpdatedAt: &before.UpdatedAt, RangePrecondition: &daemonproto.TaskRangePrecondition{Entry: "in_progress", Position: before}})
	})
	if !errors.Is(err, model.ErrConflict) {
		t.Fatalf("append after snapshot was admitted: %v", err)
	}
}
