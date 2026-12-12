package service

import (
	"context"
	"fmt"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service/batchupdate"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// batchTransitionReason is the audit-trail reason recorded for status
// transitions applied through the batch update path. It distinguishes batch
// transitions from single-task transitions in the status log.
const batchTransitionReason = "batch status transition"

// pluginBatchAdapter bridges the plugin TaskService into the
// model-neutral batchupdate runner. It implements all four runner
// collaborator interfaces (Lister, StatusValidator, LifecycleApplier,
// DataApplier) by translating between the plugin's model/storage
// types and the runner's neutral shapes, and forwarding project-aware
// validation through the optional BatchProcessLookup.
type pluginBatchAdapter struct {
	svc          *TaskService
	deps         batchupdate.Deps
	releaseID    *string
	transitioned map[string]bool
}

func (s *TaskService) newBatchAdapter() *pluginBatchAdapter {
	a := &pluginBatchAdapter{svc: s, transitioned: make(map[string]bool)}
	// Prefer the bulk LifecycleApplier when the configured
	// lifecycle store also satisfies storage.TaskBulkLifecycleStore.
	var lifecycle batchupdate.LifecycleApplier = a
	if bulkStore, ok := s.deps.Lifecycle.LifecycleStore.(storage.TaskBulkLifecycleStore); ok {
		lifecycle = &pluginBatchBulkAdapter{pluginBatchAdapter: a, bulkLifecycleStore: bulkStore}
	}
	a.deps = batchupdate.Deps{
		Lister:            a,
		StatusValidator:   a,
		LifecycleApplier:  lifecycle,
		DataApplier:       a,
		AdmitDataUpdate:   a.admitDataUpdate,
		PriorityValidator: batchupdate.PriorityValidatorFunc(func(p string) bool { return validPriorities[p] }),
		InvalidErr:        model.ErrInvalid,
		TodoStatus:        string(model.TaskStatusTodo),
		NeedsDesignStatus: string(model.TaskStatusNeedsDesign),
		CompletedStatus:   string(model.TaskStatusCompleted),
	}
	return a
}

// pluginBatchBulkAdapter exposes the runner's optional bulk lifecycle shape.
// Embedding pluginBatchAdapter keeps the per-task path available unchanged.
type pluginBatchBulkAdapter struct {
	*pluginBatchAdapter
	bulkLifecycleStore storage.TaskBulkLifecycleStore
}

// ApplyStatusTransitionsBulk implements batchupdate.BulkLifecycleApplier.
//
// On a successful bulk commit it records audit entries through an atomic
// status-log batch port when available. Without that port, or if it fails, the
// auditor records one summary row instead of attempting a non-atomic per-entry
// loop. Audit logging never affects the batch result.
func (a *pluginBatchBulkAdapter) ApplyStatusTransitionsBulk(ctx context.Context, patches []batchupdate.BulkStatusPatch) error {
	storagePatches := make([]storage.BulkTaskLifecyclePatch, 0, len(patches))
	recorded := make([]bool, len(patches))
	reason := batchTransitionReason
	for i, p := range patches {
		ua, ok := p.ExpectedUpdatedAt.(time.Time)
		if !ok {
			return fmt.Errorf("pluginBatchBulkAdapter: expectedUpdatedAt has unexpected type %T", p.ExpectedUpdatedAt)
		}
		storagePatches = append(storagePatches, storage.BulkTaskLifecyclePatch{
			TaskID:            p.TaskID,
			NewStatus:         model.TaskStatus(p.NewStatus),
			ExpectedUpdatedAt: ua,
			EnteringCompleted: p.Effect.EnteringCompleted,
			LeavingCompleted:  p.Effect.LeavingCompleted,
			ReleaseID:         a.releaseID,
			Audit:             storage.TaskLifecycleAudit{ChangedBy: model.SystemAgentID, ChangeReason: &reason, StatusHistoryRecorded: &recorded[i]},
		})
	}
	if _, err := a.bulkLifecycleStore.BulkUpdateTaskLifecycle(ctx, storagePatches); err != nil {
		return err
	}
	auditEntries := make([]model.CreateStatusTransition, 0, len(patches))
	for i, p := range patches {
		a.transitioned[p.TaskID] = true
		if recorded[i] {
			continue
		}
		auditEntries = append(auditEntries, model.CreateStatusTransition{
			TaskID:     p.TaskID,
			FromStatus: p.OldStatus,
			ToStatus:   p.NewStatus,
			ChangedBy:  model.SystemAgentID,
			Reason:     batchTransitionReason,
		})
	}
	a.svc.taskAuditor().logTransitionsBatch(ctx, auditEntries)
	return nil
}

func (a *pluginBatchAdapter) ListBatchTasks(ctx context.Context, filter batchupdate.Filter) ([]batchupdate.Task, error) {
	tasks, err := a.svc.deps.CRUD.Store.ListTasks(ctx, storage.TaskFilter{
		ProjectID: filter.ProjectID,
		ReleaseID: filter.ReleaseID,
		Status:    model.TaskStatus(filter.Status),
		// Honor the runner-supplied limit so a broad filter
		// cannot allocate a huge result slice before the post-fetch
		// MaxBatchSize cap fires. Zero means unbounded.
		Limit: filter.Limit,
	})
	if err != nil {
		return nil, err
	}
	out := make([]batchupdate.Task, len(tasks))
	for i := range tasks {
		// Capture the full task row in Raw for symmetry with the
		// host adapter so any future plugin-side CheckTransition
		// path that inspects additional task fields can do so.
		// Today the plugin lookup only receives projectID/from/to
		// strings, so Raw is set defensively.
		t := tasks[i]
		ua := t.UpdatedAt
		out[i] = batchupdate.Task{
			ID:        t.ID,
			ProjectID: t.ProjectID,
			Status:    string(t.Status),
			UpdatedAt: ua,
			Raw:       &t,
		}
	}
	return out, nil
}

func (a *pluginBatchAdapter) IsValidTargetStatus(ctx context.Context, filter batchupdate.Filter, status string) bool {
	// Parity with host: when a BatchProcessLookup is configured
	// AND the filter is project-scoped AND the lookup successfully
	// resolves a process for that project, the project's resolved
	// process authoritatively defines the legal status set. We MUST
	// NOT fall back to the static set when the lookup resolved but
	// denied — that would let a project process that intentionally
	// excludes a static-valid status silently pass through. Static
	// fallback only applies when the lookup is absent or could not
	// resolve.
	if a.svc.deps.Process.BatchProcessLookup != nil && filter.ProjectID != "" {
		allowed, resolved := a.svc.deps.Process.BatchProcessLookup.IsValidStatus(ctx, filter.ProjectID, status)
		if resolved {
			return allowed
		}
	}
	return validStatuses[model.TaskStatus(status)]
}

func (a *pluginBatchAdapter) CheckTransition(ctx context.Context, task batchupdate.Task, toStatus string) error {
	current, ok := task.Raw.(*model.Task)
	if !ok || current == nil {
		return fmt.Errorf("batch transition task snapshot unavailable: %w", model.ErrInvalid)
	}
	target := model.TaskStatus(toStatus)
	subject := TaskDataFields{ReleaseID: a.releaseID}.policySubject(current, nil)
	return a.svc.checkImplementationEntry(ctx, subject, target, taskMutationPolicy{}, nil, func() error {
		if err := a.checkTransition(ctx, task, toStatus); err != nil {
			return err
		}
		return a.svc.evaluateBoundTransition(ctx, subject, target)
	})
}

func (a *pluginBatchAdapter) checkTransition(ctx context.Context, task batchupdate.Task, toStatus string) error {
	from := model.TaskStatus(task.Status)
	to := model.TaskStatus(toStatus)

	// Parity with host: when the lookup resolves the project's
	// process, its decision is authoritative. See IsValidTargetStatus
	// for the rationale on why we MUST NOT fall back to the static
	// transition map on resolved-but-denied. Static fallback only
	// applies when the lookup is absent or could not resolve a
	// process for the project.
	if a.svc.deps.Process.BatchProcessLookup != nil && task.ProjectID != "" {
		allowed, resolved := a.svc.deps.Process.BatchProcessLookup.IsLegalTransition(ctx, task.ProjectID, task.Status, toStatus)
		if resolved {
			if !allowed {
				return fmt.Errorf("cannot transition from %q to %q under the project's process: %w",
					task.Status, toStatus, model.ErrInvalid)
			}
			return checkBatchNeedsDesignClear(from, to, task.ID)
		}
	}
	if !a.svc.isValidTransition(from, to) {
		return fmt.Errorf("cannot transition from %q to %q; %s: %w",
			from, to, a.svc.validTransitionMessage(from), model.ErrInvalid)
	}
	return checkBatchNeedsDesignClear(from, to, task.ID)
}

func checkBatchNeedsDesignClear(from, to model.TaskStatus, taskID string) error {
	if from == model.TaskStatusNeedsDesign && !needsDesignExitAllowedWithoutClear(to) {
		return fmt.Errorf("task %s is in needs_design; a bulk update cannot clear a design requirement. Clear it on the individual task via tasks update with design_cleared_by and design_cleared_reason, or store and approve a design: %w",
			taskID, model.ErrInvalid)
	}
	return nil
}

// ApplyStatusTransition implements batchupdate.LifecycleApplier.
//
// After a successful lifecycle update it writes one audit-trail entry,
// mirroring the single-task transition path so per-row batch transitions are
// visible in the status log. logTransition is a no-op when the audit StatusLog
// port is unset and swallows its own write errors, so audit logging never
// affects the batch result.
func (a *pluginBatchAdapter) ApplyStatusTransition(
	ctx context.Context,
	taskID string,
	oldStatus string,
	newStatus string,
	expectedUpdatedAt batchupdate.UpdatedAtMarker,
	effect batchupdate.LifecycleEffect,
) error {
	ua, ok := expectedUpdatedAt.(time.Time)
	if !ok {
		return fmt.Errorf("pluginBatchAdapter: expectedUpdatedAt has unexpected type %T", expectedUpdatedAt)
	}
	status := model.TaskStatus(newStatus)
	patch := taskLifecycleUpdate{
		status:            &status,
		expectedUpdatedAt: &ua,
	}
	applyCompletionLifecycleFields(&patch, effect.EnteringCompleted, effect.LeavingCompleted, nil)
	reason := batchTransitionReason
	var recorded bool
	patch.audit = storage.TaskLifecycleAudit{ChangedBy: model.SystemAgentID, ChangeReason: &reason, StatusHistoryRecorded: &recorded}
	var err error
	if a.releaseID != nil {
		port, ok := a.svc.inTransaction.(storage.TaskDataLifecycleStore)
		if !ok {
			return fmt.Errorf("batch release and status update requires combined task storage: %w", model.ErrInvalid)
		}
		_, err = port.UpdateTaskDataAndLifecycle(ctx, taskID, model.UpdateTaskData{ReleaseID: a.releaseID}, patch)
	} else {
		_, err = a.svc.updateTaskLifecycle(ctx, taskID, patch)
	}
	if err != nil {
		return err
	}
	a.transitioned[taskID] = true
	if !recorded {
		_ = a.svc.taskAuditor().logTransition(ctx, taskID, model.TaskStatus(oldStatus), status, model.SystemAgentID, reason)
	}
	return nil
}

func (a *pluginBatchAdapter) admitDataUpdate(ctx context.Context, filter batchupdate.Filter, update batchupdate.Update) error {
	return CheckBatchReleaseAddition(ctx, a.svc.inTransaction, batchDataFilter(filter), update.ReleaseID)
}

func (a *pluginBatchAdapter) ApplyDataUpdate(ctx context.Context, filter batchupdate.Filter, update batchupdate.Update) (int, error) {
	modelFilter := batchDataFilter(filter)
	if update.ReleaseID == nil || len(a.transitioned) == 0 {
		return a.svc.deps.CRUD.Store.BatchUpdateTasks(ctx, modelFilter, fromBatchNeutralUpdate(update))
	}
	// Transitioned rows already received their release via the lifecycle CAS.
	// Split the companion write so only the same-status rows get that field.
	var changedIDs, sameStatusIDs []string
	for _, id := range filter.IDs {
		if a.transitioned[id] {
			changedIDs = append(changedIDs, id)
		} else {
			sameStatusIDs = append(sameStatusIDs, id)
		}
	}
	count := len(changedIDs)
	if len(changedIDs) != 0 && (update.Priority != nil || update.AssignedTo != nil || update.EstimatedHours != nil) {
		alreadyMoved := fromBatchNeutralUpdate(update)
		alreadyMoved.ReleaseID = nil
		var err error
		count, err = a.svc.deps.CRUD.Store.BatchUpdateTasks(ctx, model.BatchTaskFilter{IDs: changedIDs}, alreadyMoved)
		if err != nil {
			return 0, err
		}
	}
	if len(sameStatusIDs) == 0 {
		return count, nil
	}
	sameCount, err := a.svc.deps.CRUD.Store.BatchUpdateTasks(ctx, model.BatchTaskFilter{IDs: sameStatusIDs}, fromBatchNeutralUpdate(update))
	return count + sameCount, err
}

func batchDataFilter(filter batchupdate.Filter) model.BatchTaskFilter {
	return model.BatchTaskFilter{
		ProjectID: filter.ProjectID,
		ReleaseID: filter.ReleaseID,
		Status:    model.TaskStatus(filter.Status),
		// Forward the captured row IDs so the storage layer scopes
		// the UPDATE to exactly the rows the runner already validated
		// and (possibly) transitioned, avoiding the status-filter
		// staleness bug.
		IDs: filter.IDs,
	}
}

// toBatchNeutralUpdate copies the plugin's model.BatchTaskUpdate into
// the neutral runner shape. Description and AcceptanceCriteria are
// plugin-model-only fields the batch storage path silently drops, so
// they are surfaced via UnsupportedFields and the runner rejects the
// call up front with a clear error.
func toBatchNeutralUpdate(in model.BatchTaskUpdate) batchupdate.Update {
	out := batchupdate.Update{
		Priority:       in.Priority,
		AssignedTo:     in.AssignedTo,
		ReleaseID:      in.ReleaseID,
		NeedsDesign:    in.NeedsDesign,
		EstimatedHours: in.EstimatedHours,
	}
	if in.Status != nil {
		s := string(*in.Status)
		out.Status = &s
	}
	if in.Description != nil {
		out.UnsupportedFields = append(out.UnsupportedFields, "description")
	}
	if in.AcceptanceCriteria != nil {
		out.UnsupportedFields = append(out.UnsupportedFields, "acceptance_criteria")
	}
	return out
}

// fromBatchNeutralUpdate reconstitutes a model.BatchTaskUpdate from
// the neutral shape for the storage handoff. Status / NeedsDesign are
// intentionally not carried — the runner strips them before calling
// ApplyDataUpdate so the storage layer's lifecycle-field rejection
// cannot trip on residual flags.
func fromBatchNeutralUpdate(in batchupdate.Update) model.BatchTaskUpdate {
	out := model.BatchTaskUpdate{
		Priority:       in.Priority,
		AssignedTo:     in.AssignedTo,
		ReleaseID:      in.ReleaseID,
		EstimatedHours: in.EstimatedHours,
	}
	if in.Status != nil {
		s := model.TaskStatus(*in.Status)
		out.Status = &s
	}
	return out
}
