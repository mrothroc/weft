package service

import (
	"context"
	"fmt"
	"strings"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

// UpdateAndTransition owns one transaction, task CAS and required history write.
// Data-only requests use the existing data path. An ambient transaction is joined;
// its owner must propagate any error to roll back the complete transaction.
func (s *TaskService) UpdateAndTransition(ctx context.Context, id string, c TaskUpdateCommand) (*model.Task, error) {
	if len(c.ClearedFields) == 0 {
		return s.updateAndTransition(ctx, id, c)
	}
	if s.inTransaction == nil && s.deps.Audit.Progress == nil {
		return nil, fmt.Errorf("text clear requires a transaction provider: %w", shared.ErrCapabilityUnavailable)
	}
	var result *model.Task
	err := s.auditTransaction(ctx, func(tx storage.Store) error {
		bound := s
		if s.inTransaction == nil {
			bound = s.InTransaction(tx)
		}
		var err error
		result, err = bound.updateAndTransition(ctx, id, c)
		if err != nil {
			return err
		}
		actor := c.ChangedBy
		if actor == "" {
			actor = model.SystemAgentID
		}
		_, err = tx.CreateStatusTransition(ctx, model.CreateStatusTransition{
			TaskID: id, FromStatus: string(result.Status), ToStatus: string(result.Status),
			ChangedBy: actor, Reason: "Explicitly cleared fields: " + strings.Join(c.ClearedFields, ", "),
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *TaskService) updateAndTransition(ctx context.Context, id string, c TaskUpdateCommand) (*model.Task, error) {
	m := taskMutation{kind: taskDataMutation, data: c.Fields, expectedUpdatedAt: c.ExpectedUpdatedAt}
	if err := validateTaskDataPriority(c.Fields); err != nil {
		return nil, err
	}
	pair, err := c.ReleaseAddition.Normalize()
	if err != nil {
		return nil, err
	}
	m.releaseAddition = pair
	var approval taskaudit.ApprovalPair
	if c.ReleaseClaimWaiver != nil {
		var err error
		approval, err = c.ReleaseClaimWaiver.normalize()
		if err != nil {
			return nil, err
		}
	}
	if c.Status == nil {
		if approval != (taskaudit.ApprovalPair{}) {
			return nil, fmt.Errorf("release claim waiver requires a claim or work transition: %w", model.ErrInvalid)
		}
		return s.updateTaskData(ctx, id, m)
	}
	m.kind, m.status, m.reason = taskCombinedMutation, *c.Status, c.Reason
	m.policy = transitionPolicy(c.Force, c.ChangedBy, false, c.DesignClear)
	m.policy.release.Approval = approval
	if s.inTransaction == nil && s.deps.Audit.Progress == nil {
		return nil, fmt.Errorf("combined update requires a transaction provider: %w", shared.ErrCapabilityUnavailable)
	}
	var result *model.Task
	err = s.auditTransaction(ctx, func(tx storage.Store) error {
		if _, ok := tx.(storage.TaskDataLifecycleStore); !ok {
			return fmt.Errorf("transactional data and lifecycle update unavailable: %w", shared.ErrCapabilityUnavailable)
		}
		bound := s.InTransaction(tx)
		if s.updatePolicyFactory != nil {
			bound.precondEval = s.updatePolicyFactory(tx)
			if s.precondEval != nil && bound.precondEval == nil {
				return fmt.Errorf("transactional update policy unavailable: %w", shared.ErrCapabilityUnavailable)
			}
		} else if s.precondEval != nil {
			return fmt.Errorf("transactional update policy unavailable: %w", shared.ErrCapabilityUnavailable)
		}
		var err error
		result, err = bound.mutateTask(ctx, id, m)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func validateTaskDataPriority(f TaskDataFields) error {
	if f.Priority != nil && !validPriorities[*f.Priority] {
		return fmt.Errorf("invalid priority %q (must be \"critical\", \"high\", \"medium\", or \"low\"): %w", *f.Priority, model.ErrInvalid)
	}
	return nil
}

func (f TaskDataFields) present() bool {
	return f.Title != nil || f.Description != nil || f.AcceptanceCriteria != nil || f.Priority != nil || f.AssignedTo != nil || f.LockedBy != nil || f.EpicID != nil || f.JourneyID != nil || f.ReleaseID != nil || f.EstimatedHours != nil || f.WSJF.Present()
}

func (f TaskDataFields) policySubject(current *model.Task, score **model.TaskWSJF) *model.Task {
	subject := *current
	for _, pair := range []struct {
		source *string
		target *string
	}{
		{f.Title, &subject.Title}, {f.Description, &subject.Description},
		{f.AcceptanceCriteria, &subject.AcceptanceCriteria}, {f.Priority, &subject.Priority},
		{f.AssignedTo, &subject.AssignedTo}, {f.LockedBy, &subject.LockedBy},
		{f.EpicID, &subject.EpicID}, {f.JourneyID, &subject.JourneyID}, {f.ReleaseID, &subject.ReleaseID},
	} {
		if pair.source != nil {
			*pair.target = *pair.source
		}
	}
	if f.EstimatedHours != nil {
		subject.EstimatedHours = *f.EstimatedHours
	}
	if score != nil {
		subject.TaskWSJF = *score
		subject.WSJF = model.FormatWSJF(*score)
	}
	return &subject
}

func (s *TaskService) persistTaskMutation(ctx context.Context, id string, m taskMutation, patch taskLifecycleUpdate, score **model.TaskWSJF) (*model.Task, error) {
	if m.kind == taskCombinedMutation {
		store, ok := s.inTransaction.(storage.TaskDataLifecycleStore)
		if !ok {
			return nil, fmt.Errorf("combined task storage unavailable: %w", shared.ErrCapabilityUnavailable)
		}
		data := m.data.storageUpdate(*patch.expectedUpdatedAt, score)
		data.ExpectedUpdatedAt = nil
		return store.UpdateTaskDataAndLifecycle(ctx, id, data, patch)
	}
	if m.kind == taskPauseMutation {
		return s.escalationPause.PauseForEscalation(ctx, id, patch, m.pending)
	}
	return s.updateTaskLifecycle(ctx, id, patch)
}

func (s *TaskService) recordCombinedTaskAudit(ctx context.Context, id string, from, to model.TaskStatus, m taskMutation) error {
	clear := from == model.TaskStatusNeedsDesign && !m.policy.force && strings.TrimSpace(m.policy.designClearedBy) != ""
	actor, reason := m.policy.changedBy, m.reason
	if actor == "" {
		actor = model.SystemAgentID
	}
	if clear {
		actor = strings.TrimSpace(m.policy.designClearedBy)
		reason = taskaudit.DesignClearReasonPrefix + strings.TrimSpace(m.policy.designClearedReason)
	}
	audit := storage.TaskLifecycleAudit{WriteStatusHistory: true, ChangedBy: actor, ChangeReason: &reason}
	_, err := s.deps.Audit.StatusLog.CreateStatusTransition(ctx, model.CreateStatusTransition{
		TaskID: id, FromStatus: string(from), ToStatus: string(to), ChangedBy: audit.ChangedBy, Reason: *audit.ChangeReason,
	})
	if err != nil && (m.data.present() || clear) {
		return err
	}
	if err != nil {
		s.logger.Warn("failed to log status transition", "task_id", id, "from_status", from, "to_status", to, "error", err)
	}
	return nil
}
