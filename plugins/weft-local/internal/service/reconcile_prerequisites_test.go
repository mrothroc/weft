package service

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/observation"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/operator"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/sqlitetest"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

func TestCheckReconcileReserveNamesChangedPrerequisite(t *testing.T) {
	t.Setenv("WEFT_WORKSPACE", "")
	ctx := t.Context()
	_, store := newPluginTestTaskService(t)
	project := createProjectForPluginTasks(t, store)
	rel, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project, Name: "claim", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	add := func(title string) string {
		task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project, ReleaseID: rel.ID, Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	a, b := add("A"), add("B")
	sqlitetest.ForceTaskStatus(t, store, a, "completed", "")
	if _, err = store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: b, DependsOnTaskID: a}); err != nil {
		t.Fatal(err)
	}
	root := store.WorkflowProjectRoot()
	err = store.WithTx(ctx, func(tx storage.Store) error {
		task, err := tx.GetTask(ctx, b)
		if err != nil {
			return err
		}
		scope, err := ReleaseActionScope(ctx, tx, rel)
		if err != nil {
			return err
		}
		d, err := ReleaseDecision(ctx, tx, root, rel, task)
		if err != nil {
			return err
		}
		actor, _ := operator.Principal(os.Geteuid())
		c := &daemonproto.ReconcileCondition{Actor: actor, Identity: reconcile.Identity{Entity: entity.Ref{Kind: "release", ID: rel.ID}, DefinitionSHA256: fmt.Sprintf("%x", sha256.Sum256(workflows.MustRead(model.ReleaseProcessName)))}, Origin: daemonproto.ActionOrigin{Gate: observation.GateReleaseShipped}, Edge: reconcile.Edge{From: "in_progress", To: "deployed"}, Scope: scope, Evidence: d.Evidence, Workflow: d.Workflow}
		if err := checkReconcileReserve(ctx, tx, root, b, c); err != nil {
			return fmt.Errorf("control: %w", err)
		}
		c.Integration = &daemonproto.ReconcileIntegration{StartCommit: strings.Repeat("b", 40), Prerequisites: []daemonproto.PrerequisiteEvidence{{Subject: entity.Ref{Kind: "task", ID: a}, Commit: strings.Repeat("a", 40)}}}
		return checkReconcileReserve(ctx, tx, root, b, c)
	})
	if !errors.Is(err, model.ErrConflict) || !strings.Contains(err.Error(), a) {
		t.Fatalf("expected conflict naming %s, got %v", a, err)
	}
}
