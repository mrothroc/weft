package embeddedstorage

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/sqlitetest"
)

func TestReconcileReleaseApplySkipsIneligibleTasks(t *testing.T) {
	ctx, f, route, req := reconcileFixture(t)
	rel, err := f.store.GetRelease(ctx, f.release)
	if err != nil {
		t.Fatal(err)
	}
	add := func(title string) string {
		task, err := f.store.CreateTask(ctx, model.CreateTask{ProjectID: rel.ProjectID, ReleaseID: rel.ID, Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	ready, claimed, blocked, design := add("ready"), add("claimed"), add("blocked"), add("design")
	sqlitetest.ForceTaskStatus(t, f.store, claimed, "claimed", "other")
	sqlitetest.ForceTaskStatus(t, f.store, design, "needs_design", "")
	if _, err = f.store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: blocked, DependsOnTaskID: ready}); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"in_progress", "planned"} {
		if state == "planned" {
			planned, err := f.store.CreateRelease(ctx, model.CreateRelease{ProjectID: rel.ProjectID, Name: "planned", Status: state})
			if err != nil {
				t.Fatal(err)
			}
			rel = planned
			req.Entity.ID = rel.ID
			ready = add("planned task")
		}
		s, err := route.Snapshot(ctx, req.Entity)
		if err != nil {
			t.Fatal(err)
		}
		edge := reconcile.Edge{From: state, To: "deployed"}
		if state == "planned" {
			edge.To = "in_progress"
		}
		p := daemonproto.ReconcileActionsParams{Identity: s.Identity, Next: &edge, Target: req.Target, ObserveOnly: true}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		reply, err := ReleaseActions(ctx, t.TempDir(), raw, func(c context.Context, fn func(storage.Store) error) error { return storage.ReadTx(c, f.store, fn) })
		if err != nil {
			t.Fatal(err)
		}
		plan, err := daemonproto.DecodeReconcileActionsResult(reply, p)
		if err != nil {
			t.Fatalf("%s %v", reply, err)
		}
		want := map[string]string{ready: "", claimed: "claimed", blocked: "incomplete_blocker", design: "approved_design_required"}
		if state == "planned" {
			want = map[string]string{ready: "release_not_in_progress"}
		}
		for _, d := range plan.Members {
			reason, ok := want[d.Subject.ID]
			if !ok || d.Reason != reason || (d.Kind == reconcile.Dispatch) != (reason == "") {
				t.Fatalf("%+v want %v", d, want)
			}
			delete(want, d.Subject.ID)
		}
		if len(want) != 0 {
			t.Fatal(want)
		}
	}
}
