package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

type taskMutationKind uint8

const (
	taskDataMutation taskMutationKind = iota
	taskTransitionMutation
	taskClearClaimMutation
	taskLifecycleMutation
	taskPauseMutation
	taskCombinedMutation
)

// taskMutationPolicy belongs to task lifecycle policy.
type taskMutationPolicy struct {
	force               bool
	changedBy           string
	skipAudit           bool
	requireAudit        bool
	designClearedBy     string
	designClearedReason string
	executionCheck      func(context.Context, *model.Task) error
	release             storage.ReleaseLifecycleIntent
}

type taskMutation struct {
	releaseAddition   taskaudit.ApprovalPair
	kind              taskMutationKind
	expectedUpdatedAt *time.Time
	data              TaskDataFields
	lifecycle         taskLifecycleFields
	status            model.TaskStatus
	reason            string
	claimedBy         string
	completedAt       *time.Time
	policy            taskMutationPolicy
	pending           *storage.PendingEscalation
	// writeHistory forces one atomic status-history row even when the mutation
	// leaves the status unchanged. Explicit workflow-edge traversals set it so the
	// edge is auditable beside its gate evaluations.
	writeHistory bool
}

// mutateTask owns the snapshot, policy, patch, CAS and audit sequence for the
// data and transition use cases. Shared claim/completion and bulk keep their owners.
func (s *TaskService) mutateTask(ctx context.Context, id string, m taskMutation) (*model.Task, error) {
	if s.requireLifecycleAudit {
		m.policy.requireAudit = true
	}
	if s.inTransaction == nil && m.kind != taskDataMutation {
		return taskLifecycleOperation(s, ctx, id, "lifecycle", func(bound *TaskService) (*model.Task, error) { return bound.mutateTaskAdmitted(ctx, id, m) })
	}
	return s.mutateTaskAdmitted(ctx, id, m)
}
func (s *TaskService) mutateTaskAdmitted(ctx context.Context, id string, m taskMutation) (*model.Task, error) {
	if m.kind == taskDataMutation || m.kind == taskCombinedMutation {
		if err := validateTaskDataPriority(m.data); err != nil {
			return nil, err
		}
	}
	var current *model.Task
	var err error
	if m.kind == taskDataMutation {
		current, err = s.deps.CRUD.Store.GetTask(ctx, id)
	} else {
		current, err = s.getTaskForLifecycle(ctx, id)
	}
	if err != nil {
		return nil, err
	}
	if m.expectedUpdatedAt != nil && !current.UpdatedAt.Equal(*m.expectedUpdatedAt) {
		return nil, fmt.Errorf("lifecycle snapshot changed for task %s: %w", id, model.ErrConflict)
	}
	if m.kind == taskDataMutation || m.kind == taskCombinedMutation {
		if err := s.checkTaskReleaseAddition(ctx, current.ReleaseID, m.data.ReleaseID, m.releaseAddition); err != nil {
			return nil, err
		}
	}
	score, err := m.data.WSJF.resolve(current.TaskWSJF)
	if err != nil {
		return nil, err
	}
	subject := current
	if m.kind == taskCombinedMutation {
		subject = m.data.policySubject(current, score)
	}
	if err := s.checkImplementationMutation(ctx, subject, m); err != nil {
		return nil, err
	}
	expected := current.UpdatedAt
	if m.expectedUpdatedAt != nil {
		expected = *m.expectedUpdatedAt
	}
	if m.kind == taskDataMutation {
		task, err := s.deps.CRUD.Store.UpdateTask(ctx, id, m.data.storageUpdate(expected, score))
		if err != nil {
			return nil, err
		}
		if err := s.recordReleaseAddition(ctx, task, "update", current.ReleaseID, m.releaseAddition); err != nil {
			return nil, err
		}
		return task, nil
	}
	patch := m.lifecyclePatch(current, expected)
	var recorded bool
	if m.kind != taskPauseMutation {
		patch.audit.ChangedBy = m.policy.changedBy
		if patch.audit.ChangedBy == "" {
			patch.audit.ChangedBy = model.SystemAgentID
		}
		patch.audit.ChangeReason = &m.reason
		if current.Status == model.TaskStatusNeedsDesign && !m.policy.force && strings.TrimSpace(m.policy.designClearedBy) != "" {
			reason := taskaudit.DesignClearReasonPrefix + strings.TrimSpace(m.policy.designClearedReason)
			patch.audit.ChangedBy = strings.TrimSpace(m.policy.designClearedBy)
			patch.audit.ChangeReason = &reason
		}
		patch.audit.StatusHistoryRecorded = &recorded
		if m.writeHistory {
			patch.audit.WriteStatusHistory = true
		}
	}
	patch.audit.Release = m.policy.release
	patch.audit.SkipDesignEntryCheck = m.policy.force
	result, err := s.persistTaskMutation(ctx, id, m, patch, score)
	if err != nil {
		return nil, err
	}
	if !recorded && m.kind != taskPauseMutation && patch.status != nil && *patch.status != current.Status {
		policy := m.policy
		if m.kind == taskLifecycleMutation {
			// Raw lifecycle updates historically have ordinary best-effort audit only.
			policy.designClearedBy, policy.designClearedReason = "", ""
		}
		if m.kind == taskCombinedMutation {
			err = s.recordCombinedTaskAudit(ctx, id, current.Status, *patch.status, m)
		} else {
			err = s.recordTransitionAudit(ctx, id, current.Status, *patch.status, result.UpdatedAt, policy, m.reason)
		}
		if err != nil {
			return nil, err
		}
	}
	if err := s.recordReleaseAddition(ctx, result, "update", current.ReleaseID, m.releaseAddition); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *TaskService) checkTaskMutation(ctx context.Context, current *model.Task, m taskMutation) error {
	if m.kind == taskDataMutation {
		return nil
	}
	if m.kind == taskLifecycleMutation {
		if m.lifecycle.status == nil {
			return nil
		}
		target := *m.lifecycle.status
		if !s.isValidStatus(ctx, current, target) {
			return fmt.Errorf("invalid status %q for this project's process: %w", target, model.ErrInvalid)
		}
		if target != current.Status && !m.policy.force {
			if err := s.checkTransition(ctx, current, target); err != nil {
				return err
			}
			return s.evaluateBoundTransition(ctx, current, target)
		}
		return nil
	}
	if err := s.checkTransitionPreconditions(ctx, current, m.status, m.status != current.Status, m.policy); err != nil {
		return err
	}
	if (m.kind == taskTransitionMutation || m.kind == taskCombinedMutation) && (m.status == model.TaskStatusClaimed || m.status == model.TaskStatusInProgress) && strings.TrimSpace(m.claimedBy) == "" && strings.TrimSpace(current.ClaimedBy) == "" {
		return fmt.Errorf("transition to %q requires a claimant; supply TaskTransitionCommand.ClaimedBy: %w", m.status, model.ErrInvalid)
	}
	return nil
}

func (f TaskDataFields) storageUpdate(expected time.Time, score **model.TaskWSJF) model.UpdateTaskData {
	return model.UpdateTaskData{Title: f.Title, Description: f.Description, AcceptanceCriteria: f.AcceptanceCriteria, Priority: f.Priority, AssignedTo: f.AssignedTo, LockedBy: f.LockedBy, EpicID: f.EpicID, JourneyID: f.JourneyID, ReleaseID: f.ReleaseID, EstimatedHours: f.EstimatedHours, Score: score, ExpectedUpdatedAt: &expected}
}

func transitionPolicy(force bool, actor string, skip bool, clear *TaskDesignClear) taskMutationPolicy {
	p := taskMutationPolicy{force: force, changedBy: actor, skipAudit: skip}
	if clear != nil {
		p.designClearedBy, p.designClearedReason = clear.Actor, clear.Reason
	}
	return p
}

// UpdateData applies data intent under the command's single version token.
func (s *TaskService) UpdateData(ctx context.Context, id string, c TaskDataUpdate) (*model.Task, error) {
	pair, err := c.ReleaseAddition.Normalize()
	if err != nil {
		return nil, err
	}
	return s.updateTaskData(ctx, id, taskMutation{kind: taskDataMutation, data: c.Fields, expectedUpdatedAt: c.ExpectedUpdatedAt, releaseAddition: pair})
}

// TransitionTask applies a policy-checked lifecycle transition.
func (s *TaskService) TransitionTask(ctx context.Context, id string, c TaskTransitionCommand) (*model.Task, error) {
	mutation := transitionMutation(c)
	if c.ReleaseClaimWaiver != nil {
		approval, err := c.ReleaseClaimWaiver.normalize()
		if err != nil {
			return nil, err
		}
		mutation.policy.release.Approval = approval
	}
	if c.RequireAudit {
		if c.SkipAudit {
			return nil, fmt.Errorf("required_audit_conflicts_with_skip: %w", model.ErrInvalid)
		}
		bound, err := s.requiredAuditTransaction()
		if err != nil {
			return nil, err
		}
		return bound.mutateTask(ctx, id, mutation)
	}
	return s.mutateTask(ctx, id, mutation)
}

func transitionMutation(c TaskTransitionCommand) taskMutation {
	policy := transitionPolicy(c.Force, c.ChangedBy, c.SkipAudit, c.DesignClear)
	policy.requireAudit = c.RequireAudit
	return taskMutation{kind: taskTransitionMutation, status: c.Status, reason: c.Reason, expectedUpdatedAt: c.ExpectedUpdatedAt, claimedBy: c.ClaimedBy, completedAt: c.CompletedAt, policy: policy}
}

// TransitionTaskAndClearClaim transitions and clears runtime claim ownership.
func (s *TaskService) TransitionTaskAndClearClaim(ctx context.Context, id string, c TaskClearClaimCommand) (*model.Task, error) {
	return s.mutateTask(ctx, id, clearClaimMutation(c))
}

func clearClaimMutation(c TaskClearClaimCommand) taskMutation {
	return taskMutation{kind: taskClearClaimMutation, status: c.Status, reason: c.Reason, expectedUpdatedAt: c.ExpectedUpdatedAt, policy: transitionPolicy(c.Force, c.ChangedBy, c.SkipAudit, c.DesignClear)}
}

// ApplyTaskLifecycle applies explicit lifecycle fields. A non-forced status
// change checks legality and bound preconditions. Field-only writes have no edge.
func (s *TaskService) ApplyTaskLifecycle(ctx context.Context, id string, c TaskLifecycleCommand) (*model.Task, error) {
	if c.Status != nil && !c.Force && s.inTransaction != nil {
		s = s.bindAdmittedPolicies()
	}
	return s.mutateTask(ctx, id, taskMutation{kind: taskLifecycleMutation, expectedUpdatedAt: c.ExpectedUpdatedAt, reason: c.Reason, policy: transitionPolicy(c.Force, c.ChangedBy, c.SkipAudit, nil), lifecycle: c.lifecycleFields()})
}

func fixedClaimClear(status model.TaskStatus, c TaskClaimClearIntent) taskMutation {
	return clearClaimMutation(TaskClearClaimCommand{Status: status, Reason: c.Reason, ExpectedUpdatedAt: c.ExpectedUpdatedAt, Force: c.Force, ChangedBy: c.ChangedBy, SkipAudit: c.SkipAudit, DesignClear: c.DesignClear})
}

// BlockTask blocks a task and clears its runtime claim.
func (s *TaskService) BlockTask(ctx context.Context, id string, c TaskClaimClearIntent) (*model.Task, error) {
	return s.mutateTask(ctx, id, fixedClaimClear(model.TaskStatusBlocked, c))
}

// FailTask records failure as blocked and clears its runtime claim.
func (s *TaskService) FailTask(ctx context.Context, id string, c TaskClaimClearIntent) (*model.Task, error) {
	return s.mutateTask(ctx, id, fixedClaimClear(model.TaskStatusBlocked, c))
}

// EscalateTask escalates a task and clears its runtime claim.
func (s *TaskService) EscalateTask(ctx context.Context, id string, c TaskClaimClearIntent) (*model.Task, error) {
	return s.mutateTask(ctx, id, fixedClaimClear(model.TaskStatusEscalated, c))
}

func (s *TaskService) pauseMutation(c TaskPauseCommand, pending *storage.PendingEscalation) taskMutation {
	m := taskMutation{kind: taskClearClaimMutation, status: model.TaskStatusEscalated, reason: c.Reason, expectedUpdatedAt: c.ExpectedUpdatedAt, policy: transitionPolicy(c.Force, c.ChangedBy, c.SkipAudit, c.DesignClear), pending: pending}
	if s.escalationPause != nil {
		m.kind = taskPauseMutation
	}
	return m
}

// PauseTask parks work using the atomic queue pause when configured.
func (s *TaskService) PauseTask(ctx context.Context, id string, c TaskPauseCommand) (*model.Task, error) {
	return s.mutateTask(ctx, id, s.pauseMutation(c, nil))
}

// PauseTaskWithEscalation atomically parks work with required escalation intent.
func (s *TaskService) PauseTaskWithEscalation(ctx context.Context, id string, c TaskPauseEscalationCommand) (*model.Task, error) {
	if c.Pending == nil || s.escalationPause == nil {
		return nil, fmt.Errorf("worker escalation requires atomic intent storage: %w", model.ErrInvalid)
	}
	pause := TaskPauseCommand{Reason: c.Reason, ExpectedUpdatedAt: c.ExpectedUpdatedAt, Force: c.Force, ChangedBy: c.ChangedBy, SkipAudit: c.SkipAudit, DesignClear: c.DesignClear}
	return s.mutateTask(ctx, id, s.pauseMutation(pause, c.Pending))
}
