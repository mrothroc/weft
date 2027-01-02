package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/result"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/observation"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/operator"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/workspacescope"
	"wefthq.dev/weft/plugins/weft-local/workflows"
	scopecontract "wefthq.dev/weft/sdlc-contract/workspacescope"
)

func evidenceDigest(v ...any) (string, error) {
	b, err := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(b)), err
}

func ReleaseActionScope(ctx context.Context, tx storage.Store, rel *model.Release) (string, error) {
	workspace := os.Getenv("WEFT_WORKSPACE")
	if workspace != "" {
		ws, _ := tx.(storage.WorkspaceStore)
		allowed := workspacescope.Resolve(ctx, ws, workspace, scopecontract.Request{})
		if allowed.Code != "" || !slices.Contains(allowed.ProjectIDs, rel.ProjectID) {
			return "", model.ErrForbidden
		}
	}
	id, err := sqlite.AdhocStoreID(ctx, tx)
	if err != nil {
		return "", err
	}
	return evidenceDigest(id, workspace, rel)
}

// ReleaseDecision is shared by observation and the signed reserve transaction.
func ReleaseDecision(ctx context.Context, tx storage.Store, root string, rel *model.Release, t *model.Task) (daemonproto.SubjectDecision, error) {
	d := daemonproto.SubjectDecision{Subject: entity.Ref{Kind: "task", ID: t.ID}}
	if t.ProjectID != rel.ProjectID || t.ReleaseID != rel.ID {
		return d, model.ErrForbidden
	}
	var err error
	d.Evidence, err = evidenceDigest(t)
	if err != nil {
		return d, err
	}
	switch {
	case rel.Status != "in_progress":
		d.Reason = "release_not_in_progress"
	case t.ClaimedBy != "" || t.Status == model.TaskStatusClaimed:
		d.Reason = "claimed"
	case t.LockedBy != "":
		d.Reason = "task_busy"
	case t.Status != model.TaskStatusTodo && t.Status != model.TaskStatusReadyForImplementation && t.Status != model.TaskStatusNeedsDesign:
		d.Reason = "not_dispatchable"
	}
	if d.Reason != "" {
		return d, nil
	}
	var approval designapproval.Resolution
	design, err := tx.GetDesignByTaskID(ctx, t.ID)
	if err == nil {
		approval, err = designapproval.ResolveDesign(ctx, designapproval.PortsFromStore(tx), design)
		if err != nil {
			return d, err
		}
	} else if !errors.Is(err, model.ErrNotFound) {
		return d, err
	}
	if t.Status == model.TaskStatusNeedsDesign && !approval.ApprovalValid {
		d.Reason = "approved_design_required"
		return d, nil
	}
	deps, err := tx.ListTaskDependencies(ctx, storage.TaskDependencyFilter{TaskID: t.ID})
	if err != nil {
		return d, err
	}
	var blockers []string
	for _, e := range deps {
		b, err := tx.GetTask(ctx, e.DependsOnTaskID)
		if err != nil {
			return d, err
		}
		if b.ProjectID != rel.ProjectID {
			return d, model.ErrForbidden
		}
		hash, err := evidenceDigest(e, b.ID, b.UpdatedAt, b.Status)
		if err != nil {
			return d, err
		}
		blockers = append(blockers, hash)
		if b.Status != model.TaskStatusCompleted {
			d.Reason = "incomplete_blocker"
		}
	}
	slices.Sort(blockers)
	d.Evidence, err = evidenceDigest(t, approval, blockers)
	if err != nil || d.Reason != "" {
		return d, err
	}
	lookup := NewWorkflowProcessDefinitionLookup(tx, root)
	name, def, err := lookup.ResolveWorkflowStart(ctx, t)
	if err != nil {
		return d, err
	}
	definition := def.DefinitionCopy()
	if !definition.ClaimableStates()[string(t.Status)] {
		d.Reason = "not_dispatchable"
		return d, nil
	}
	if _, err := AdhocWorkflowEntry(ctx, tx, t, definition, string(t.Status)); err != nil {
		var declined *daemonproto.WorkflowEntryDeclinedError
		var protocol interface{ ErrorKind() string }
		if errors.As(err, &declined) || errors.Is(err, model.ErrInvalid) || errors.As(err, &protocol) && protocol.ErrorKind() == daemonproto.ErrorKindWorkflowStartDeclined {
			d.Reason = "prerequisite_refused"
			return d, nil
		}
		return d, err
	}
	policy := NewSDLCPrerequisitePolicy(WithPrerequisiteReleaseStore(tx), WithPrerequisiteProcessDefinitions(lookup))
	check, err := policy.CheckPrerequisites(ctx, t, false)
	if err != nil {
		return d, err
	}
	if !check.MayBegin {
		d.Reason = "prerequisite_refused"
		return d, nil
	}
	file, err := process.LoadProjectWorkflowFile(root)
	if err != nil {
		return d, err
	}
	var data []byte
	if file != nil {
		name = file.Definition.Name
		data = file.Data
		d.Evidence, err = evidenceDigest(d.Evidence, file.StageOverrides)
	} else {
		if name == "default" {
			name = model.TaskProcessName
		}
		data, err = workflows.Read(name)
	}
	if err != nil {
		return d, err
	}
	d.ProcessName = name
	d.Workflow = fmt.Sprintf("%x", sha256.Sum256(data))
	d.Kind = reconcile.Dispatch
	d.Authority = result.AuthorityAgent
	return d, nil
}

func checkReconcileReserve(ctx context.Context, tx storage.Store, root, id string, c *daemonproto.ReconcileCondition) error {
	actor, ok := operator.Principal(os.Geteuid())
	yaml := workflows.MustRead(model.ReleaseProcessName)
	if !ok || actor != c.Actor || c.Identity.Entity.Kind != "release" ||
		c.Identity.DefinitionSHA256 != fmt.Sprintf("%x", sha256.Sum256(yaml)) ||
		c.Origin.Gate != observation.GateReleaseShipped || c.Edge.From != "in_progress" || c.Edge.To != "deployed" {
		return model.ErrForbidden
	}
	rel, err := tx.GetRelease(ctx, c.Identity.Entity.ID)
	if err != nil {
		return err
	}
	scope, err := ReleaseActionScope(ctx, tx, rel)
	if err != nil {
		return err
	}
	t, err := tx.GetTask(ctx, id)
	if err != nil {
		return err
	}
	if c.Integration != nil {
		if err := checkPrerequisites(ctx, tx, root, rel, t, c.Integration); err != nil {
			return err
		}
	}
	d, err := ReleaseDecision(ctx, tx, root, rel, t)
	if err != nil {
		return err
	}
	if scope != c.Scope || d.Kind != reconcile.Dispatch || d.Evidence != c.Evidence || d.Workflow != c.Workflow {
		return model.ErrConflict
	}
	return nil
}
