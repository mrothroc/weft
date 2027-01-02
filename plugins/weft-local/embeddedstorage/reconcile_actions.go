package embeddedstorage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"sort"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/observation"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/operator"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func ReleaseActions(ctx context.Context, root string, raw json.RawMessage, read func(context.Context, func(storage.Store) error) error) (json.RawMessage, error) {
	p, err := daemonproto.DecodeReconcileActionsParams(raw)
	if err != nil {
		return nil, err
	}
	if p.Entity.Kind != "release" {
		return nil, reconcileError("lifecycle_unsupported")
	}
	actor, ok := operator.Principal(os.Geteuid())
	if !ok {
		return nil, reconcileError("access_denied")
	}
	out := daemonproto.ReconcileActionsResult{Actor: actor, ReconcileActionsParams: p, Members: []daemonproto.SubjectDecision{}}
	err = read(ctx, func(tx storage.Store) error {
		view, err := releaseSnapshot(ctx, tx, p.Entity)
		if err != nil {
			return err
		}
		if view.snapshot.Identity != p.Identity {
			return reconcileError("snapshot_mismatch")
		}
		rel, err := tx.GetRelease(ctx, p.Entity.ID)
		if err != nil {
			return err
		}
		out.Scope, err = service.ReleaseActionScope(ctx, tx, rel)
		if err != nil {
			return err
		}
		// A settled task changes the aggregate counts and titles. Keep the
		// other deployment evidence pinned across sibling admissions.
		input, _ := view.evidence.Data.(gates.ReleaseDeployInput)
		input.CompletedTaskCount = 0
		input.IncompleteTaskTitles = nil
		input.CompletedDesignApprovals = nil
		shared, err := json.Marshal([]any{input, view.git})
		if err != nil {
			return err
		}
		out.Shared = fmt.Sprintf("%x", sha256.Sum256(shared))
		for _, declaration := range view.snapshot.Bindings {
			b := declaration.Binding
			if p.Next == nil || b.Edge != *p.Next || b.Gate != observation.GateReleaseShipped || p.Target != "deployed" {
				continue
			}
			verdict, err := view.observe(ctx, reconcile.Observation{Identity: p.Identity, Binding: b})
			if err != nil {
				return err
			}
			for i, v := range verdict.Violations {
				if v.Type == "completeness" {
					out.Origin = &daemonproto.ActionOrigin{Gate: b.Gate, Binding: &b.BindingIndex, Violation: &i}
					break
				}
			}
		}
		tasks, err := tx.ListTasksForReleases(ctx, []string{rel.ID})
		if err != nil {
			return err
		}
		sort.Slice(tasks, func(i, j int) bool { return tasks[i].ID < tasks[j].ID })
		for i := range tasks {
			t := &tasks[i]
			if t.Status == model.TaskStatusCompleted || t.Status == model.TaskStatusCancelled {
				continue
			}
			d, err := service.ReleaseDecision(ctx, tx, root, rel, t)
			if err != nil {
				return err
			}
			if out.Origin == nil && d.Kind != "" {
				d.Kind = ""
				d.Authority = ""
				d.ProcessName, d.Workflow = "", ""
				d.Reason = "no_applicable_transition"
			}
			out.Members = append(out.Members, d)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func ReleasePrerequisites(ctx context.Context, root string, raw json.RawMessage, read func(context.Context, func(storage.Store) error) error) (json.RawMessage, error) {
	p, err := daemonproto.DecodeReconcilePrerequisitesParams(raw)
	if err != nil {
		return nil, err
	}
	if p.Entity.Kind != "release" || p.Subject.Kind != "task" {
		return nil, reconcileError("lifecycle_unsupported")
	}
	if _, ok := operator.Principal(os.Geteuid()); !ok {
		return nil, reconcileError("access_denied")
	}
	out := daemonproto.ReconcilePrerequisitesResult{ReconcilePrerequisitesParams: p}
	err = read(ctx, func(tx storage.Store) error {
		view, err := releaseSnapshot(ctx, tx, p.Entity)
		if err != nil {
			return err
		}
		if view.snapshot.Identity != p.Identity {
			return reconcileError("snapshot_mismatch")
		}
		rel, err := tx.GetRelease(ctx, p.Entity.ID)
		if err != nil {
			return err
		}
		task, err := tx.GetTask(ctx, p.Subject.ID)
		if err != nil {
			return err
		}
		decision, err := service.ReleaseDecision(ctx, tx, root, rel, task)
		if err != nil {
			return err
		}
		if decision.Kind != reconcile.Dispatch {
			return reconcileError("snapshot_mismatch")
		}
		out.Prerequisites, err = service.ReleasePrerequisites(ctx, tx, root, rel, task)
		return err
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}
