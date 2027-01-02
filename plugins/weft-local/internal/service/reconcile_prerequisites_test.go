package service

import (
	"context"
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
		c.Integration = &daemonproto.ReconcileIntegration{Subject: d.Subject, StartCommit: strings.Repeat("b", 40), Prerequisites: []daemonproto.PrerequisiteEvidence{{Subject: entity.Ref{Kind: "task", ID: a}, DeliveredCommit: strings.Repeat("a", 40)}}}
		return checkReconcileReserve(ctx, tx, root, b, c)
	})
	if !errors.Is(err, model.ErrConflict) || !strings.Contains(err.Error(), a) {
		t.Fatalf("expected conflict naming %s, got %v", a, err)
	}
}

type prerequisiteGraph struct {
	storage.Store
	edges map[string][]string
}

func (g prerequisiteGraph) ListTaskDependencies(_ context.Context, f storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	var edges []model.TaskDependency
	for _, dep := range g.edges[f.TaskID] {
		edges = append(edges, model.TaskDependency{TaskID: f.TaskID, DependsOnTaskID: dep})
	}
	return edges, nil
}

func TestReconcilePrerequisiteGraph(t *testing.T) {
	ctx := t.Context()
	_, store := newPluginTestTaskService(t)
	project := createProjectForPluginTasks(t, store)
	rel, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project, Name: "graph", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	add := func(title string) *model.Task {
		task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project, ReleaseID: rel.ID, Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	a, b, c, d := add("A"), add("B"), add("C"), add("D")
	root := store.WorkflowProjectRoot()
	t.Run("subject binding and removed deliveries", func(t *testing.T) {
		proof := &daemonproto.ReconcileIntegration{Subject: entity.Ref{Kind: "task", ID: b.ID}, StartCommit: strings.Repeat("a", 40), Prerequisites: []daemonproto.PrerequisiteEvidence{}}
		if err := checkPrerequisites(ctx, store, root, rel, a, proof); !errors.Is(err, model.ErrConflict) {
			t.Fatalf("wrong subject: %v", err)
		}
		proof.Subject.ID = a.ID
		if err := checkPrerequisites(ctx, store, root, rel, a, proof); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{b.ID, c.ID} {
			proof.Prerequisites = append(proof.Prerequisites, daemonproto.PrerequisiteEvidence{Subject: entity.Ref{Kind: "task", ID: id}, DeliveredCommit: proof.StartCommit})
		}
		if err := checkPrerequisites(ctx, store, root, rel, a, proof); !errors.Is(err, model.ErrConflict) || !strings.Contains(err.Error(), b.ID) {
			t.Fatalf("expected first removed prerequisite %s, got %v", b.ID, err)
		}
	})

	// SQLite prevents cycles at insertion, so supply the corrupt edges at read time.
	g := prerequisiteGraph{store, map[string][]string{d.ID: {b.ID, c.ID}, b.ID: {a.ID}, c.ID: {a.ID}}}
	if got, err := ReleasePrerequisites(ctx, g, root, rel, d); err != nil || len(got) != 3 {
		t.Fatalf("diamond: %v %v", got, err)
	}
	g.edges[a.ID] = []string{b.ID}
	if _, err := ReleasePrerequisites(ctx, g, root, rel, d); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("cycle: %v", err)
	}
}
