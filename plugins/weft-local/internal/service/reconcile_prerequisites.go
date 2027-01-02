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
	seen := map[string]bool{}
	queue := []string{t.ID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		deps, err := tx.ListTaskDependencies(ctx, storage.TaskDependencyFilter{TaskID: id})
		if err != nil {
			return nil, err
		}
		for _, edge := range deps {
			dep := edge.DependsOnTaskID
			if dep == t.ID {
				return nil, fmt.Errorf("cyclic prerequisite %s: %w", dep, model.ErrConflict)
			}
			if seen[dep] {
				continue
			}
			seen[dep] = true
			queue = append(queue, dep)
			task, err := tx.GetTask(ctx, dep)
			if err != nil {
				return nil, err
			}
			if task.ProjectID != rel.ProjectID {
				return nil, model.ErrForbidden
			}
			e := daemonproto.PrerequisiteEvidence{Subject: entity.Ref{Kind: "task", ID: dep}, Missing: true}
			completion, err := tasks.signedTaskCompletion(ctx, root, task)
			if err != nil && !errors.Is(err, model.ErrConflict) {
				return nil, err
			}
			run := completion.Result
			if err == nil && daemonproto.ValidReconcileCommit(run.ResultBaseCommit) && daemonproto.ValidReconcileCommit(run.ResultHeadCommit) {
				e.Commit = run.ResultHeadCommit
				e.Missing = false
			}
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Subject.ID < out[j].Subject.ID })
	return out, nil
}

func checkPrerequisites(ctx context.Context, tx storage.Store, root string, rel *model.Release, t *model.Task, proof *daemonproto.ReconcileIntegration) error {
	if !daemonproto.ValidReconcileCommit(proof.StartCommit) || proof.Prerequisites == nil {
		return fmt.Errorf("missing integration proof: %w", model.ErrConflict)
	}
	current, err := ReleasePrerequisites(ctx, tx, root, rel, t)
	if err != nil {
		return err
	}
	want := make(map[entity.Ref]string, len(proof.Prerequisites))
	for _, e := range proof.Prerequisites {
		if e.Missing || !daemonproto.ValidReconcileCommit(e.Commit) || want[e.Subject] != "" {
			return fmt.Errorf("invalid prerequisite %s: %w", e.Subject.ID, model.ErrConflict)
		}
		want[e.Subject] = e.Commit
	}
	for _, e := range current {
		if e.Missing || want[e.Subject] != e.Commit {
			return fmt.Errorf("prerequisite %s delivery unproven or changed: %w", e.Subject.ID, model.ErrConflict)
		}
		delete(want, e.Subject)
	}
	for ref := range want {
		return fmt.Errorf("prerequisite %s removed: %w", ref.ID, model.ErrConflict)
	}
	return nil
}
