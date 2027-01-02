package service

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// ReleasePrerequisites reads the full dependency closure in the caller's
// transaction. Shared ancestors contribute exactly one entry.
func ReleasePrerequisites(ctx context.Context, tx storage.Store, root string, rel *model.Release, t *model.Task) ([]daemonproto.PrerequisiteEvidence, error) {
	if t.ReleaseID != rel.ID || t.ProjectID != rel.ProjectID {
		return nil, model.ErrForbidden
	}
	tasks := NewTaskService(DepsFromFullStore(tx), WithCompletionDefinitions(NewWorkflowProcessDefinitionLookup(tx, root))).InTransaction(tx)
	out := []daemonproto.PrerequisiteEvidence{}
	active := map[string]bool{}
	done := map[string]bool{}
	var visit func(string) error
	visit = func(id string) error {
		active[id] = true
		deps, err := tx.ListTaskDependencies(ctx, storage.TaskDependencyFilter{TaskID: id})
		if err != nil {
			return err
		}
		for _, edge := range deps {
			dep := edge.DependsOnTaskID
			if active[dep] {
				return fmt.Errorf("cyclic prerequisite %s: %w", dep, model.ErrConflict)
			}
			if done[dep] {
				continue
			}

			task, err := tx.GetTask(ctx, dep)
			if err != nil {
				return err
			}
			if task.ProjectID != rel.ProjectID {
				return model.ErrForbidden
			}
			e := daemonproto.PrerequisiteEvidence{Subject: entity.Ref{Kind: "task", ID: dep}, Missing: true}
			completion, err := tasks.signedTaskCompletion(ctx, root, task)
			if err != nil && !errors.Is(err, model.ErrConflict) {
				return err
			}
			run := completion.Result
			if err == nil && daemonproto.ValidReconcileCommit(run.ResultBaseCommit) && daemonproto.ValidReconcileCommit(run.ResultHeadCommit) {
				e.DeliveredCommit = run.ResultHeadCommit
				e.Missing = false
			}
			out = append(out, e)
			if err := visit(dep); err != nil {
				return err
			}
		}

		delete(active, id)
		done[id] = true
		return nil
	}
	if err := visit(t.ID); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Subject.ID < out[j].Subject.ID })
	return out, nil
}

func checkPrerequisites(ctx context.Context, tx storage.Store, root string, rel *model.Release, t *model.Task, proof *daemonproto.ReconcileIntegration) error {
	if proof.Subject != (entity.Ref{Kind: "task", ID: t.ID}) {
		return fmt.Errorf("integration subject differs from task %s: %w", t.ID, model.ErrConflict)
	}
	if !daemonproto.ValidReconcileCommit(proof.StartCommit) || proof.Prerequisites == nil {
		return fmt.Errorf("missing integration proof: %w", model.ErrConflict)
	}
	current, err := ReleasePrerequisites(ctx, tx, root, rel, t)
	if err != nil {
		return err
	}
	want := make(map[entity.Ref]string, len(proof.Prerequisites))
	for _, e := range proof.Prerequisites {
		if e.Missing || !daemonproto.ValidReconcileCommit(e.DeliveredCommit) || want[e.Subject] != "" {
			return fmt.Errorf("invalid prerequisite %s: %w", e.Subject.ID, model.ErrConflict)
		}
		want[e.Subject] = e.DeliveredCommit
	}
	for _, e := range current {
		if e.Missing || want[e.Subject] != e.DeliveredCommit {
			return fmt.Errorf("prerequisite %s delivery unproven or changed: %w", e.Subject.ID, model.ErrConflict)
		}
		delete(want, e.Subject)
	}
	for _, e := range proof.Prerequisites {
		if _, ok := want[e.Subject]; ok {
			return fmt.Errorf("prerequisite %s removed: %w", e.Subject.ID, model.ErrConflict)
		}
	}
	return nil
}
