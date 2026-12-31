package service

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/operator"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

func TestReconcileReserveRefusesNewBlocker(t *testing.T) {
	ctx, root := t.Context(), t.TempDir()
	store, err := storeinit.OpenSQLite(filepath.Join(root, "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "reserve"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "release", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	add := func(title string) *model.Task {
		task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, ReleaseID: release.ID, Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	task, blocker := add("ready"), add("dependency")
	release, err = store.GetRelease(ctx, release.ID)
	if err != nil {
		t.Fatal(err)
	}
	task, err = store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	d, err := ReleaseDecision(ctx, store, root, release, task)
	if err != nil || d.Kind != reconcile.Dispatch {
		t.Fatal(d, err)
	}
	scope, err := ReleaseActionScope(ctx, store, release)
	if err != nil {
		t.Fatal(err)
	}
	actor, _ := operator.Principal(os.Geteuid())
	condition := &daemonproto.ReconcileCondition{
		Actor: actor, Scope: scope, Workflow: d.Workflow, Evidence: d.Evidence,
		Origin:   daemonproto.ActionOrigin{Gate: "release_shipped", Binding: new(int), Violation: new(int)},
		Edge:     reconcile.Edge{From: "in_progress", To: "deployed"},
		Identity: reconcile.Identity{Entity: entity.Ref{Kind: "release", ID: release.ID}, DefinitionSHA256: fmt.Sprintf("%x", sha256.Sum256(workflows.MustRead(model.ReleaseProcessName)))},
	}
	if err := checkReconcileReserve(ctx, store, root, task.ID, condition); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: task.ID, DependsOnTaskID: blocker.ID}); err != nil {
		t.Fatal(err)
	}
	if err := checkReconcileReserve(ctx, store, root, task.ID, condition); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("accepted stale permission: %v", err)
	}
}
