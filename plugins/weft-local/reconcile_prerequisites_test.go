package weftlocal

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/embeddedstorage"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/sqlitetest"
)

func TestReconcilePrerequisitesSignedDeliveryAndMissingEvidence(t *testing.T) {
	t.Setenv("WEFT_WORKSPACE", "")
	f := newTaskAttest(t)
	ctx := f.ctx
	a, err := f.store.GetTask(ctx, f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	head, err := releasecode.Head(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := f.store.CreateRelease(ctx, model.CreateRelease{ProjectID: a.ProjectID, Name: "delivery", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	dependent := func(title, blocker string) string {
		task, err := f.store.CreateTask(ctx, model.CreateTask{ProjectID: a.ProjectID, ReleaseID: rel.ID, Title: title})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: task.ID, DependsOnTaskID: blocker}); err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	b := dependent("B", a.ID)
	c := dependent("C", b)
	d := dependent("D", a.ID)
	sqlitetest.ForceTaskStatus(t, f.store.(*sqlite.SQLiteStore), b, "completed", "")
	read := func(ctx context.Context, fn func(storage.Store) error) error { return storage.ReadTx(ctx, f.store, fn) }
	req := daemonproto.ReconcileSnapshotParams{Entity: entity.Ref{Kind: "release", ID: rel.ID}}
	raw, _ := json.Marshal(req)
	reply, err := embeddedstorage.ReconcileRelease(ctx, daemonproto.MethodReconcileSnapshot, raw, read)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := daemonproto.DecodeReconcileSnapshotResult(reply, req)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("worker credential refused before storage", func(t *testing.T) {
		t.Setenv("WEFT_WORKER_CREDENTIAL", "worker")
		query, err := json.Marshal(daemonproto.ReconcilePrerequisitesParams{Identity: snap.Identity, Subject: entity.Ref{Kind: "task", ID: d}, ObserveOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := embeddedstorage.ReleasePrerequisites(ctx, f.root, query, func(context.Context, func(storage.Store) error) error {
			t.Fatal("unauthorized inquiry reached storage")
			return nil
		}); err == nil {
			t.Fatal("accepted worker credential")
		}
	})
	ineligible := daemonproto.ReconcilePrerequisitesParams{Identity: snap.Identity, Subject: entity.Ref{Kind: "task", ID: b}, ObserveOnly: true}
	raw, _ = json.Marshal(ineligible)
	if _, err := embeddedstorage.ReleasePrerequisites(ctx, f.root, raw, read); err == nil {
		t.Error("accepted completed subject")
	}
	for id, want := range map[string]map[string]string{d: {a.ID: head}, c: {a.ID: head, b: ""}} {
		p := daemonproto.ReconcilePrerequisitesParams{Identity: snap.Identity, Subject: entity.Ref{Kind: "task", ID: id}, ObserveOnly: true}
		raw, _ = json.Marshal(p)
		reply, err = embeddedstorage.ReleasePrerequisites(ctx, f.root, raw, read)
		if err != nil {
			t.Fatal(err)
		}
		got, err := daemonproto.DecodeReconcilePrerequisitesResult(reply, p)
		if err != nil {
			t.Fatal(err)
		}
		p.Revision += "stale"
		raw, _ = json.Marshal(p)
		if _, err := embeddedstorage.ReleasePrerequisites(ctx, f.root, raw, read); err == nil {
			t.Fatal("accepted stale revision")
		}
		for _, e := range got.Prerequisites {
			commit, ok := want[e.Subject.ID]
			if !ok || e.DeliveredCommit != commit || e.Missing != (commit == "") {
				t.Fatalf("unexpected evidence %+v, want %v", e, want)
			}
			delete(want, e.Subject.ID)
		}
		if len(want) != 0 {
			t.Fatal(want)
		}
	}
}
