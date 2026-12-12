package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// TaskDependencyReader supplies direct implementation prerequisites.
// Keeping it separate from claim policy preserves parallel design admission.
type TaskDependencyReader interface {
	ListTaskDependencies(context.Context, storage.TaskDependencyFilter) ([]model.TaskDependency, error)
}

const claimFirstGuidance = "claim first using the explicit claim operation (tasks claim)"

func (s *TaskService) checkImplementationMutation(ctx context.Context, current *model.Task, m taskMutation) error {
	target := m.status
	if m.kind == taskLifecycleMutation && m.lifecycle.status != nil {
		target = *m.lifecycle.status
	}
	var claimRefusal error
	if (m.kind == taskTransitionMutation || m.kind == taskCombinedMutation) &&
		(target == model.TaskStatusClaimed || target == model.TaskStatusInProgress) &&
		strings.TrimSpace(m.claimedBy) == "" && strings.TrimSpace(current.ClaimedBy) == "" &&
		s.isValidStatus(ctx, current, target) {
		claimRefusal = fmt.Errorf("transition to %q requires a claimant. %s: %w", target, claimFirstGuidance, model.ErrInvalid)
	}
	return s.checkImplementationEntry(ctx, current, target, m.policy, claimRefusal, func() error { return s.checkTaskMutation(ctx, current, m) })
}

// checkImplementationEntry owns the one prerequisite observation per ordinary
// entry attempt, including decoration of an earlier design refusal.
func (s *TaskService) checkImplementationEntry(ctx context.Context, current *model.Task, target model.TaskStatus, policy taskMutationPolicy, claimRefusal error, validate func() error) error {
	ordinaryEntry := !policy.force && target == model.TaskStatusInProgress && current.Status != target
	primary := claimRefusal
	// A supplied clear still has a target restriction when the claim check
	// would otherwise return before the transition preconditions.
	if current.Status == model.TaskStatusNeedsDesign &&
		(ordinaryEntry || (!policy.force && claimRefusal != nil && policy.hasDesignClear())) {
		if designRefusal := s.checkDesignClearGuard(current, target, policy); designRefusal != nil {
			primary = designRefusal
			if claimRefusal != nil {
				primary = fmt.Errorf("%w. %s", designRefusal, claimFirstGuidance)
			}
		}
	}
	if primary == nil {
		primary = validate()
	}
	if !ordinaryEntry {
		return primary
	}
	if primary != nil && !errors.Is(primary, model.ErrInvalid) {
		return primary
	}
	blockers, err := s.unfinishedImplementationBlockers(ctx, current.ID)
	if err != nil {
		verification := fmt.Errorf("task %s cannot verify blocking dependencies before in_progress: %w", current.ID, err)
		if primary != nil {
			return fmt.Errorf("%w. %s", primary, verification)
		}
		return verification
	}
	if primary != nil {
		if len(blockers) != 0 {
			return fmt.Errorf("%w. Unfinished blocking task ids: %s. Complete the blocking tasks or remove dependencies that are no longer required before implementation entry", primary, strings.Join(blockers, ", "))
		}
		return primary
	}
	if len(blockers) != 0 {
		return fmt.Errorf("task %s cannot enter in_progress; unfinished blocking task ids: %s. Complete the blocking tasks or remove dependencies that are no longer required, then retry implementation entry: %w", current.ID, strings.Join(blockers, ", "), model.ErrInvalid)
	}
	return nil
}

func (s *TaskService) unfinishedImplementationBlockers(ctx context.Context, id string) ([]string, error) {
	if s.deps.Dependencies == nil || s.deps.CRUD.Store == nil {
		return nil, errors.New("implementation dependency reader unavailable")
	}
	edges, err := s.deps.Dependencies.ListTaskDependencies(ctx, storage.TaskDependencyFilter{TaskID: id})
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(edges))
	for _, edge := range edges {
		ids = append(ids, edge.DependsOnTaskID)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	blockers := make([]string, 0, len(ids))
	for _, prerequisite := range ids {
		task, err := s.deps.CRUD.Store.GetTask(ctx, prerequisite)
		if err != nil {
			return nil, err
		}
		if task == nil {
			return nil, fmt.Errorf("blocking task %s is missing", prerequisite)
		}
		if task.Status != model.TaskStatusCompleted {
			blockers = append(blockers, prerequisite)
		}
	}
	return blockers, nil
}
