package entityservice

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

// tasksAdapter wires KindTask into Provider. Translates neutral entity
// ops to *service.TaskService calls.
//
// Filter field translation:
//
//   - "project_id" (eq) -> storage.TaskFilter.ProjectID
//   - "epic_id" (eq) -> storage.TaskFilter.EpicID
//   - "journey_id" (eq) -> storage.TaskFilter.JourneyID
//   - "release_id" (eq) -> storage.TaskFilter.ReleaseID
//   - "status" (eq) -> storage.TaskFilter.Status
//   - "priority" (eq) -> storage.TaskFilter.Priority
//   - "assigned_to" (eq) -> storage.TaskFilter.AssignedTo
//   - "claimed_before" (before) -> storage.TaskFilter.ClaimedBefore
//
// Lifecycle (Transition) dispatch table:
//
//   - claimed -> TaskService.Claim (requires Extras["agent_id"])
//   - todo (from claimed/in_progress) -> TaskService.Release
//     (requires Extras["agent_id"], Reason)
//   - completed -> TaskService.Complete (requires Extras["agent_id"], Reason)
//   - any other target -> TaskService.Transition (force-bypass when
//     Extras["force"] == true)
//
// OCC: weft-local tasks use UpdatedAt time-based OCC; the Version token
// is formatted as RFC3339Nano. The adapter parses op.IfMatchVersion via
// parseOCCToken before dispatching.
type tasksAdapter struct {
	svc *service.TaskService
}

func newTasksAdapter(svc *service.TaskService) *kindAdapter {
	a := &tasksAdapter{svc: svc}
	return &kindAdapter{
		capabilities: entity.Capabilities{
			Create:      true,
			Get:         true,
			List:        true,
			Update:      true,
			Delete:      true,
			BatchUpdate: true,
			Lifecycle:   true,
			// History is provided via the status_log Kind in Sub-PR 3, not
			// directly through TaskService. Capabilities.History stays
			// false here so the host facade fails fast.
		},
		create:      a.create,
		get:         a.get,
		list:        a.list,
		update:      a.update,
		delete:      a.delete,
		batchUpdate: a.batchUpdate,
		transition:  a.transition,
	}
}

func (a *tasksAdapter) create(ctx context.Context, op entity.CreateOp) (entity.Record, error) {
	projectID, err := payloadString(op.Data, "project_id")
	if err != nil {
		return entity.Record{}, err
	}
	epicID, err := payloadString(op.Data, "epic_id")
	if err != nil {
		return entity.Record{}, err
	}
	journeyID, err := payloadString(op.Data, "journey_id")
	if err != nil {
		return entity.Record{}, err
	}
	releaseID, err := payloadString(op.Data, "release_id")
	if err != nil {
		return entity.Record{}, err
	}
	title, err := payloadString(op.Data, "title")
	if err != nil {
		return entity.Record{}, err
	}
	desc, err := payloadString(op.Data, "description")
	if err != nil {
		return entity.Record{}, err
	}
	ac, err := payloadString(op.Data, "acceptance_criteria")
	if err != nil {
		return entity.Record{}, err
	}
	status, err := payloadString(op.Data, "status")
	if err != nil {
		return entity.Record{}, err
	}
	priority, err := payloadString(op.Data, "priority")
	if err != nil {
		return entity.Record{}, err
	}
	assignedTo, err := payloadString(op.Data, "assigned_to")
	if err != nil {
		return entity.Record{}, err
	}
	needsDesign, err := payloadBool(op.Data, "needs_design")
	if err != nil {
		return entity.Record{}, err
	}
	estimatedHours, err := payloadFloat64(op.Data, "estimated_hours")
	if err != nil {
		return entity.Record{}, err
	}
	score, err := taskWSJFEdit(op.Data)
	if err != nil {
		return entity.Record{}, err
	}
	approval, err := taskReleaseAdditionApproval(op.Data)
	if err != nil {
		return entity.Record{}, err
	}
	t, err := a.svc.Create(ctx, model.CreateTask{
		ProjectID:          projectID,
		EpicID:             epicID,
		JourneyID:          journeyID,
		ReleaseID:          releaseID,
		Title:              title,
		Description:        desc,
		AcceptanceCriteria: ac,
		Status:             status,
		Priority:           priority,
		AssignedTo:         assignedTo,
		NeedsDesign:        needsDesign,
		EstimatedHours:     estimatedHours,
	}, service.WithTaskWSJF(score), service.WithReleaseAdditionApproval(approval))
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return taskToRecord(t), nil
}

func (a *tasksAdapter) get(ctx context.Context, op entity.GetOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("task Ref.ID is required")
	}
	t, err := a.svc.Get(ctx, op.Ref.ID)
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return taskToRecord(t), nil
}

func (a *tasksAdapter) list(ctx context.Context, op entity.ListOp) ([]entity.Record, error) {
	allowed := map[string]bool{
		"project_id":     true,
		"epic_id":        true,
		"journey_id":     true,
		"release_id":     true,
		"status":         true,
		"priority":       true,
		"assigned_to":    true,
		"claimed_before": true,
	}
	if err := validateFilterFields(op.Filter, allowed); err != nil {
		return nil, err
	}
	projectID, err := filterEqString(op.Filter, "project_id")
	if err != nil {
		return nil, err
	}
	epicID, err := filterEqString(op.Filter, "epic_id")
	if err != nil {
		return nil, err
	}
	journeyID, err := filterEqString(op.Filter, "journey_id")
	if err != nil {
		return nil, err
	}
	releaseID, err := filterEqString(op.Filter, "release_id")
	if err != nil {
		return nil, err
	}
	status, err := filterEqString(op.Filter, "status")
	if err != nil {
		return nil, err
	}
	priority, err := filterEqString(op.Filter, "priority")
	if err != nil {
		return nil, err
	}
	assignedTo, err := filterEqString(op.Filter, "assigned_to")
	if err != nil {
		return nil, err
	}
	claimedBefore, err := filterBeforeTime(op.Filter, "claimed_before")
	if err != nil {
		return nil, err
	}
	offset, err := pageOffset(op.Page.Cursor)
	if err != nil {
		return nil, err
	}
	rows, err := a.svc.List(ctx, storage.TaskFilter{
		ProjectID:     projectID,
		EpicID:        epicID,
		JourneyID:     journeyID,
		ReleaseID:     releaseID,
		Status:        model.TaskStatus(status),
		Priority:      priority,
		AssignedTo:    assignedTo,
		ClaimedBefore: claimedBefore,
		Limit:         op.Page.Limit,
		Offset:        offset,
	})
	var isolation *sqlite.TaskIsolationError
	if err != nil && !errors.As(err, &isolation) {
		return nil, translateError(err)
	}
	out := make([]entity.Record, 0, len(rows))
	for i := range rows {
		out = append(out, taskToRecord(&rows[i]))
	}
	return out, err
}

func (a *tasksAdapter) update(ctx context.Context, op entity.UpdateOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("task Ref.ID is required")
	}
	title, err := payloadStringPtr(op.Data, "title")
	if err != nil {
		return entity.Record{}, err
	}
	desc, err := payloadStringPtr(op.Data, "description")
	if err != nil {
		return entity.Record{}, err
	}
	ac, err := payloadStringPtr(op.Data, "acceptance_criteria")
	if err != nil {
		return entity.Record{}, err
	}
	priority, err := payloadStringPtr(op.Data, "priority")
	if err != nil {
		return entity.Record{}, err
	}
	assignedTo, err := payloadStringPtr(op.Data, "assigned_to")
	if err != nil {
		return entity.Record{}, err
	}
	epicID, err := payloadStringPtr(op.Data, "epic_id")
	if err != nil {
		return entity.Record{}, err
	}
	journeyID, err := payloadStringPtr(op.Data, "journey_id")
	if err != nil {
		return entity.Record{}, err
	}
	releaseID, err := payloadStringPtr(op.Data, "release_id")
	if err != nil {
		return entity.Record{}, err
	}
	estimatedHours, err := payloadFloat64Ptr(op.Data, "estimated_hours")
	if err != nil {
		return entity.Record{}, err
	}
	expected, err := parseOCCToken(op.IfMatchVersion)
	if err != nil {
		return entity.Record{}, err
	}
	score, err := taskWSJFEdit(op.Data)
	if err != nil {
		return entity.Record{}, err
	}
	approval, err := taskReleaseAdditionApproval(op.Data)
	if err != nil {
		return entity.Record{}, err
	}
	t, err := a.svc.UpdateData(ctx, op.Ref.ID, service.TaskDataUpdate{Fields: service.TaskDataFields{
		Title:              title,
		Description:        desc,
		AcceptanceCriteria: ac,
		Priority:           priority,
		AssignedTo:         assignedTo,
		EpicID:             epicID,
		JourneyID:          journeyID,
		ReleaseID:          releaseID,
		EstimatedHours:     estimatedHours,
		WSJF:               score,
	}, ExpectedUpdatedAt: expected, ReleaseAddition: approval})
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return taskToRecord(t), nil
}

func taskReleaseAdditionApproval(data map[string]any) (taskpolicy.ReleaseAdditionApproval, error) {
	var approval taskpolicy.ReleaseAdditionApproval
	for key, out := range map[string]**string{
		taskpolicy.ReleaseAdditionApprover: &approval.ApprovedBy,
		taskpolicy.ReleaseAdditionReason:   &approval.Reason,
	} {
		if data[key] == nil {
			continue
		}
		value, err := payloadStringPtr(data, key)
		if err != nil {
			return approval, err
		}
		*out = value
	}
	return approval, nil
}

func (a *tasksAdapter) delete(ctx context.Context, op entity.DeleteOp) error {
	if op.Ref.ID == "" {
		return errInvalidf("task Ref.ID is required")
	}
	return translateError(a.svc.Delete(ctx, op.Ref.ID))
}

func (a *tasksAdapter) batchUpdate(ctx context.Context, op entity.BatchUpdateOp) (int, error) {
	for _, field := range []string{"clear_wsjf", "wsjf_user_value", "wsjf_time_criticality", "wsjf_risk_reduction", "wsjf_job_size",
		"wsjf", "wsjf_scored_by", "wsjf_scored_at"} {
		if _, supplied := op.Data[field]; supplied {
			return 0, errInvalidf("batch_update on task: %s is unsupported", field)
		}
	}

	if op.Filter.IsEmpty() {
		return 0, errInvalidf("batch_update on task: filter is required")
	}
	if err := validateFilterFields(op.Filter, map[string]bool{
		"project_id": true,
		"release_id": true,
		"status":     true,
	}); err != nil {
		return 0, err
	}
	projectID, err := filterEqString(op.Filter, "project_id")
	if err != nil {
		return 0, err
	}
	releaseID, err := filterEqString(op.Filter, "release_id")
	if err != nil {
		return 0, err
	}
	statusFilter, err := filterEqString(op.Filter, "status")
	if err != nil {
		return 0, err
	}

	for _, field := range []string{taskpolicy.ReleaseAdditionApprover, taskpolicy.ReleaseAdditionReason} {
		if _, exists := op.Data[field]; exists {
			return 0, errInvalidf("%s applies only to individual task create or update", field)
		}
	}

	// Translate payload to BatchTaskUpdate.
	bu := model.BatchTaskUpdate{}
	if status, err := payloadStringPtr(op.Data, "status"); err != nil {
		return 0, err
	} else if status != nil {
		ts := model.TaskStatus(*status)
		bu.Status = &ts
	}
	if priority, err := payloadStringPtr(op.Data, "priority"); err != nil {
		return 0, err
	} else if priority != nil {
		bu.Priority = priority
	}
	if assignedTo, err := payloadStringPtr(op.Data, "assigned_to"); err != nil {
		return 0, err
	} else if assignedTo != nil {
		bu.AssignedTo = assignedTo
	}
	if releaseIDPtr, err := payloadStringPtr(op.Data, "release_id"); err != nil {
		return 0, err
	} else if releaseIDPtr != nil {
		bu.ReleaseID = releaseIDPtr
	}
	if needsDesign, err := payloadBoolPtr(op.Data, "needs_design"); err != nil {
		return 0, err
	} else if needsDesign != nil {
		bu.NeedsDesign = needsDesign
	}
	if eh, err := payloadFloat64Ptr(op.Data, "estimated_hours"); err != nil {
		return 0, err
	} else if eh != nil {
		bu.EstimatedHours = eh
	}
	if desc, err := payloadStringPtr(op.Data, "description"); err != nil {
		return 0, err
	} else if desc != nil {
		bu.Description = desc
	}
	if ac, err := payloadStringPtr(op.Data, "acceptance_criteria"); err != nil {
		return 0, err
	} else if ac != nil {
		bu.AcceptanceCriteria = ac
	}

	// "_force" is a leading-underscore control key in op.Data because
	// BatchUpdateOp has no Extras field; the underscore signals "not a
	// persisted column" and avoids collision with entity payload keys
	// (model.BatchTaskUpdate does not have a Force field).
	force, err := payloadBool(op.Data, "_force")
	if err != nil {
		return 0, err
	}

	n, err := a.svc.BatchUpdate(ctx,
		model.BatchTaskFilter{
			ProjectID: projectID,
			ReleaseID: releaseID,
			Status:    model.TaskStatus(statusFilter),
		},
		bu,
		force,
	)
	if err != nil {
		return n, translateError(err)
	}
	return n, nil
}

// transition dispatches the lifecycle change to the appropriate
// TaskService method based on op.Stage. The adapter pattern uses op.Extras
// to carry stage-specific metadata that does not fit the neutral op
// shape:
//
//   - "agent_id" (string) — required for claim, release, complete.
//   - "force" (bool) — bypass state-machine validation for generic
//     transitions.
//   - "changed_by" (string) — actor recorded in the lifecycle audit entry
//     when "agent_id" is not applicable (e.g. system-initiated edits).
//
// The Reason field on entity.LifecycleOp is forwarded to whichever service
// method records a reason. The ActorID field is used as the fallback agent
// identity when Extras does not specify one.
func (a *tasksAdapter) transition(ctx context.Context, op entity.LifecycleOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("task Ref.ID is required")
	}
	if op.Stage == "" {
		return entity.Record{}, errInvalidf("lifecycle stage is required")
	}

	stage := model.TaskStatus(op.Stage)
	agentID := op.ActorID
	if v, ok := op.Extras["agent_id"]; ok {
		if s, ok := v.(string); ok && s != "" {
			agentID = s
		}
	}
	changedBy := agentID
	if v, ok := op.Extras["changed_by"]; ok {
		if s, ok := v.(string); ok && s != "" {
			changedBy = s
		}
	}
	force := false
	if v, ok := op.Extras["force"]; ok {
		if b, ok := v.(bool); ok {
			force = b
		}
	}

	// Dispatch to the specialized service methods that carry side effects
	// (work_log, status_log, agent counters).
	switch stage {
	case model.TaskStatusClaimed:
		if agentID == "" {
			return entity.Record{}, errInvalidf("claim transition requires Extras.agent_id or ActorID")
		}
		t, err := a.svc.Claim(ctx, op.Ref.ID, agentID)
		if err != nil {
			return entity.Record{}, translateError(err)
		}
		return taskToRecord(t), nil

	case model.TaskStatusTodo:
		// If the task is currently claimed/in_progress, this is a release;
		// otherwise it is a normal transition. The service layer's Release
		// enforces the agent match; the caller must supply Extras.agent_id.
		current, gerr := a.svc.Get(ctx, op.Ref.ID)
		if gerr != nil {
			return entity.Record{}, translateError(gerr)
		}
		if current.Status == model.TaskStatusClaimed || current.Status == model.TaskStatusInProgress {
			if agentID == "" {
				return entity.Record{}, errInvalidf("release transition requires Extras.agent_id or ActorID")
			}
			t, err := a.svc.Release(ctx, op.Ref.ID, agentID, op.Reason)
			if err != nil {
				return entity.Record{}, translateError(err)
			}
			return taskToRecord(t), nil
		}
		// fall through to generic Transition.

	case model.TaskStatusCompleted:
		if agentID == "" {
			return entity.Record{}, errInvalidf("complete transition requires Extras.agent_id or ActorID")
		}
		t, err := a.svc.Complete(ctx, op.Ref.ID, agentID, op.Reason)
		if err != nil {
			return entity.Record{}, translateError(err)
		}
		return taskToRecord(t), nil
	}

	// Generic transition for all other targets (in_progress, escalated,
	// blocked, needs_design, design_ready, ready_for_implementation,
	// cancelled, plus the to-todo path for non-claimed sources).
	//
	// IfMatchVersion is a real OCC precondition here, not an ignorable
	// hint: pass it through as ExpectedUpdatedAt so a stale token fails
	// closed with ErrConflict instead of silently overwriting a concurrent
	// writer (lost update).
	expected, err := parseOCCToken(op.IfMatchVersion)
	if err != nil {
		return entity.Record{}, err
	}
	command := service.TaskTransitionCommand{
		Status: stage, Reason: op.Reason, Force: force, ChangedBy: changedBy, ExpectedUpdatedAt: expected,
	}
	clearActor, hasClearActor := op.Extras["design_cleared_by"].(string)
	clearReason, hasClearReason := op.Extras["design_cleared_reason"].(string)
	if hasClearActor || hasClearReason {
		command.DesignClear = &service.TaskDesignClear{Actor: clearActor, Reason: clearReason}
	}
	t, err := a.svc.TransitionTask(ctx, op.Ref.ID, command)
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return taskToRecord(t), nil
}

func taskToRecord(t *model.Task) entity.Record {
	if t == nil {
		return entity.Record{}
	}
	data := map[string]any{
		"id":                  t.ID,
		"project_id":          t.ProjectID,
		"epic_id":             t.EpicID,
		"journey_id":          t.JourneyID,
		"release_id":          t.ReleaseID,
		"title":               t.Title,
		"description":         t.Description,
		"acceptance_criteria": t.AcceptanceCriteria,
		"status":              string(t.Status),
		"priority":            t.Priority,
		"assigned_to":         t.AssignedTo,
		"claimed_by":          t.ClaimedBy,
		"estimated_hours":     t.EstimatedHours,
		"created_at":          timeToAny(t.CreatedAt),
		"updated_at":          timeToAny(t.UpdatedAt),
	}
	if score := t.TaskWSJF; score != nil {
		data["wsjf_user_value"] = score.UserValue
		data["wsjf_time_criticality"] = score.TimeCriticality
		data["wsjf_risk_reduction"] = score.RiskReduction
		data["wsjf_job_size"] = score.JobSize
		data["wsjf_scored_by"] = score.ScoredBy
		data["wsjf_scored_at"] = timeToAny(score.ScoredAt)
		data["wsjf"] = t.WSJF
	}
	if t.ClaimedAt != nil {
		data["claimed_at"] = timePtrToAny(t.ClaimedAt)
	}
	if t.CompletedAt != nil {
		data["completed_at"] = timePtrToAny(t.CompletedAt)
	}
	return entity.Record{
		Ref:       entity.Ref{Kind: KindTask, ID: t.ID},
		Lifecycle: entity.LifecycleStage(t.Status),
		Version:   occToken(t.UpdatedAt),
		CreatedAt: t.CreatedAt,
		UpdatedAt: t.UpdatedAt,
		Data:      data,
	}
}

func taskWSJFEdit(data map[string]any) (service.TaskWSJFEdit, error) {
	var edit service.TaskWSJFEdit
	for _, name := range []string{"wsjf", "wsjf_scored_by", "wsjf_scored_at"} {
		if _, supplied := data[name]; supplied {
			return edit, errInvalidf("%s is read-only", name)
		}
	}
	for _, factor := range []struct {
		name   string
		target **int
	}{
		{"wsjf_user_value", &edit.UserValue},
		{"wsjf_time_criticality", &edit.TimeCriticality},
		{"wsjf_risk_reduction", &edit.RiskReduction},
		{"wsjf_job_size", &edit.JobSize},
	} {
		if value, supplied := data[factor.name]; supplied {
			raw, err := json.Marshal(value)
			if err != nil {
				return edit, errInvalidf("%s must be an integer from 1 to 10", factor.name)
			}
			n, err := model.ParseWSJFFactor(factor.name, raw)
			if err != nil {
				return edit, translateError(err)
			}
			*factor.target = &n
		}
	}
	var err error
	edit.AgentID, err = payloadString(data, "agent_id")
	if err != nil {
		return edit, err
	}
	_, edit.AgentSupplied = data["agent_id"]
	edit.Clear, err = payloadBool(data, "clear_wsjf")
	return edit, err
}
