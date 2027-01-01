package service

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

var errFixPositionChanged = errors.New("fix position changed")

// FixPosition runs both in the preparation snapshot and under the reserve writer.
func (c *AdhocTaskCoordinator) FixPosition(ctx context.Context, tx storage.Store, q daemonproto.FixQuery) (p daemonproto.FixPosition, err error) {
	if q.Attachment != c.Attachment {
		return p, model.ErrConflict
	}
	t, err := tx.GetTask(ctx, q.Task)
	if err != nil {
		return p, err
	}
	if t.Status != model.TaskStatusCompleted || t.ClaimedBy != "" || t.LockedBy != "" {
		return p, model.ErrConflict
	}
	p.Query = q
	p.Scope, err = sqlite.AdhocTaskScope(ctx, tx, c.Attachment, q.Task)
	if err != nil {
		return p, err
	}
	p.Updated = t.UpdatedAt.UTC()
	svc := c.TaskService(tx).InTransaction(tx)
	rows, err := svc.ListTaskStatusHistory(ctx, storage.StatusLogFilter{TaskID: q.Task, Descending: true})
	if err != nil {
		return p, err
	}
	for _, r := range rows {
		a := r.ActionAudit
		if r.ToStatus != string(model.TaskStatusCompleted) || a == nil || a.Event != taskaudit.EndEvent || a.Run == nil || a.Run.ResultBranch != q.Branch {
			continue
		}
		if p.Completion != "" {
			return p, model.ErrConflict
		}
		p.Completion, p.RunID, p.Base, p.Head = r.ID, a.Run.RunID, a.Run.ResultBaseCommit, a.Run.ResultHeadCommit
	}
	if p.Completion == "" {
		return p, model.ErrNotFound
	}
	_, checked, err := NewWorkflowProcessDefinitionLookup(tx, c.Root).ResolveWorkflowStart(ctx, t)
	if err != nil {
		return p, err
	}
	def := checked.DefinitionCopy()
	fp, err := daemonproto.WorkflowDefinitionFingerprint(def)
	if err != nil || fp != q.Fingerprint || def.Name != q.Process || !hasDesignStage(def) || !process.NewStateMachine(def).IsLegalTransition("completed", "todo") {
		return p, model.ErrConflict
	}
	next := *t
	next.Status = model.TaskStatusTodo
	p.Entry, err = AdhocWorkflowEntry(ctx, tx, &next, def, "todo")
	if err != nil || p.Entry != "todo" {
		return p, model.ErrConflict
	}
	p.Stage, p.Action = "in_progress", "implement"
	d, err := tx.GetDesignByTaskID(ctx, q.Task)
	if errors.Is(err, model.ErrNotFound) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	if d == nil || d.Status != string(model.DesignStatusApproved) {
		return p, model.ErrConflict
	}
	p.StoredRef, p.Revision = d.ID, designapproval.ArtifactRevision(d)
	return p, nil
}

func (c *AdhocTaskCoordinator) reopenFix(ctx context.Context, tx storage.Store, svc *TaskService, f *daemonproto.FixPrecondition, actor string) (string, error) {
	p, err := c.FixPosition(ctx, tx, f.Position.Query)
	if err != nil || p != f.Position {
		return "", errFixPositionChanged
	}
	_, err = svc.TransitionTask(ctx, p.Query.Task, TaskTransitionCommand{Status: model.TaskStatusTodo, ChangedBy: actor, Reason: f.Reason(), ExpectedUpdatedAt: &p.Updated, RequireAudit: true})
	if err != nil {
		return "", err
	}
	rows, err := svc.ListTaskStatusHistory(ctx, storage.StatusLogFilter{TaskID: p.Query.Task, Descending: true})
	if err != nil {
		return "", err
	}
	for _, r := range rows {
		if r.FromStatus == "completed" && r.ToStatus == "todo" && r.ChangedBy == actor && r.Reason == f.Reason() && r.ID != "" {
			return r.ID, nil
		}
	}
	return "", model.ErrConflict
}
