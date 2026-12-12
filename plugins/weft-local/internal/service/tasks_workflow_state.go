package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskworkflow"
)

// WithWorkflowStateDefinitions supplies the authoritative process for state entry.
func WithWorkflowStateDefinitions(definitions ProcessDefinitionLookup) TaskServiceOption {
	return func(s *TaskService) { s.workflowDefinitions = definitions }
}

func workflowProgressStatus(status model.TaskStatus) bool {
	switch status {
	case model.TaskStatusClaimed, model.TaskStatusInProgress, model.TaskStatusNeedsDesign, model.TaskStatusDesignReady, model.TaskStatusReadyForImplementation:
		return true
	default:
		return false
	}
}

func workflowStateIntents(def *process.ProcessDefinition) (map[string]model.TaskStatus, error) {
	return taskworkflow.StateIntents(def)
}

func workflowStateDisposition(current, intent model.TaskStatus) (bool, bool) {
	if intent == "" || current == intent {
		return false, true
	}
	switch intent {
	case model.TaskStatusClaimed:
		if current == model.TaskStatusInProgress {
			return false, true
		}
		return current == model.TaskStatusReadyForImplementation, current == model.TaskStatusReadyForImplementation
	case model.TaskStatusNeedsDesign:
		if current == model.TaskStatusDesignReady || current == model.TaskStatusReadyForImplementation {
			return false, true
		}
		return current == model.TaskStatusClaimed, current == model.TaskStatusClaimed
	case model.TaskStatusDesignReady:
		if current == model.TaskStatusReadyForImplementation {
			return false, true
		}
		return current == model.TaskStatusNeedsDesign, current == model.TaskStatusNeedsDesign
	case model.TaskStatusReadyForImplementation:
		return current == model.TaskStatusDesignReady, current == model.TaskStatusDesignReady
	case model.TaskStatusInProgress:
		return current == model.TaskStatusClaimed, current == model.TaskStatusClaimed
	default:
		return false, false
	}
}

// ExecutionPreconditionEvaluator checks an execution edge, whose names need not
// be storage statuses. The supplied definition is the acknowledgment snapshot.
type ExecutionPreconditionEvaluator func(context.Context, *model.Task, *process.ProcessDefinition, string, string) error

func WithExecutionPreconditionEvaluator(evaluate ExecutionPreconditionEvaluator) TaskServiceOption {
	return func(s *TaskService) { s.executionPrecondEval = evaluate }
}

// EnterWorkflowState projects an explicit execution entry onto the guarded lifecycle.
// Empty from identifies run start; nonempty from selects the traversed execution edge.
func (s *TaskService) EnterWorkflowState(ctx context.Context, id, actor, from, state string) error {
	current, err := s.getTaskForLifecycle(ctx, id)
	if err != nil {
		return err
	}
	if !workflowProgressStatus(current.Status) || strings.TrimSpace(current.ClaimedBy) == "" {
		return fmt.Errorf("workflow state %q requires an owned work session, current status %q: %w", state, current.Status, model.ErrInvalid)
	}
	if current.ClaimedBy != actor {
		return fmt.Errorf("workflow state %q owner mismatch: %w", state, &TaskOwnerMismatch{TaskID: current.ID})
	}
	if s.workflowDefinitions == nil || s.precondEval == nil {
		return fmt.Errorf("workflow state %q requires definition and precondition evaluator wiring: %w", state, model.ErrInvalid)
	}
	def, err := s.workflowDefinitions.ProcessDefinitionForTask(ctx, current)
	if err != nil {
		return err
	}
	intents, err := workflowStateIntents(def)
	if err != nil {
		return err
	}
	if _, ok := def.States[state]; !ok || state == "" {
		return fmt.Errorf("unknown workflow state %q: %w", state, model.ErrInvalid)
	}
	// The storage StateMachine rejects identity edges; explicit execution self-loops are traversals.
	declared := process.NewStateMachine(def).IsLegalTransition(from, state) || (from == state && slices.Contains(def.Transitions[from], state))
	if from != "" && !declared {
		return fmt.Errorf("undeclared workflow edge %q -> %q: %w", from, state, model.ErrInvalid)
	}
	intent := intents[state]
	changed, allowed := workflowStateDisposition(current.Status, intent)
	if !allowed && from == "" && current.Status == model.TaskStatusClaimed && intent == model.TaskStatusReadyForImplementation {
		allowed, err = s.poolRunClaimedFromReady(ctx, current.ID)
		if err != nil {
			return err
		}
	}
	if !allowed {
		err := s.checkImplementationEntry(ctx, current, intent, taskMutationPolicy{}, nil, func() error {
			return fmt.Errorf("workflow state %q intends %q from status %q out of order: %w", state, intent, current.Status, model.ErrInvalid)
		})
		return fmt.Errorf("workflow state %q out of order: %w", state, err)
	}
	checks := MatchingPreconditionChecks(def.Preconditions, from, state)
	after := current
	ownedEntry := intent == model.TaskStatusClaimed || intent == model.TaskStatusInProgress
	// Every traversed non-terminal edge is recorded in the status history even
	// when the projected status does not change, so an auditor can correlate it
	// with the gate evaluations on the same edge. Entering a terminal state is
	// already covered by the completion write, so no separate row is recorded.
	recordTraversal := from != "" && !def.States[state].Terminal
	if changed || recordTraversal || (from != "" && (ownedEntry || len(checks) > 0)) {
		if intent == "" {
			intent = current.Status
		}
		reason := "workflow entered " + state
		if recordTraversal {
			reason = reason + " from " + from
		}
		// A traversal whose projected status is already satisfied must not write a
		// status change; recording the edge against the current status keeps the
		// history honest without attempting an illegal backward transition.
		target := intent
		if !changed {
			target = current.Status
		}
		mutation := transitionMutation(TaskTransitionCommand{Status: target, Reason: reason, ChangedBy: actor, ExpectedUpdatedAt: &current.UpdatedAt})
		mutation.writeHistory = recordTraversal
		if from != "" {
			if ownedEntry {
				mutation.policy.release.From = from
				mutation.policy.release.To = state
			}
			// One execution selector replaces the storage selector for a traversed edge.
			mutation.policy.executionCheck = func(ctx context.Context, task *model.Task) error {
				if s.executionPrecondEval != nil {
					return s.executionPrecondEval(ctx, task, def, from, state)
				}
				if len(checks) == 0 {
					return nil
				}
				return fmt.Errorf("execution precondition evaluator unavailable for %q -> %q: %w", from, state, model.ErrInvalid)
			}
		}
		after, err = s.mutateTask(ctx, id, mutation)
		if err != nil {
			return fmt.Errorf("workflow state %q: %w", state, err)
		}
	}
	if s.deps.Audit.Progress == nil {
		return fmt.Errorf("workflow state receipt store unavailable")
	}
	notes, err := json.Marshal(struct {
		Kind    string           `json:"kind"`
		From    string           `json:"from"`
		State   string           `json:"state"`
		Before  model.TaskStatus `json:"before"`
		After   model.TaskStatus `json:"after"`
		Changed bool             `json:"changed"`
		Actor   string           `json:"actor"`
	}{"workflow_state_entry", from, state, current.Status, after.Status, changed, actor})
	if err != nil {
		return err
	}
	return s.auditTransaction(ctx, func(store storage.Store) error {
		latest, err := store.GetTask(ctx, id)
		if err != nil {
			return err
		}
		if latest.ClaimedBy != current.ClaimedBy {
			return fmt.Errorf("workflow state %q owner mismatch: %w", state, &TaskOwnerMismatch{TaskID: id})
		}
		if !latest.UpdatedAt.Equal(after.UpdatedAt) {
			return fmt.Errorf("workflow state receipt snapshot changed: %w", model.ErrConflict)
		}
		rows, err := store.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: id})
		if err != nil {
			return err
		}
		pct := 0
		if len(rows) > 0 {
			pct = rows[len(rows)-1].Percentage
		}
		_, err = store.CreateTaskProgress(ctx, model.CreateTaskProgress{TaskID: id, Percentage: pct, Notes: string(notes)})
		return err
	})
}

func (s *TaskService) poolRunClaimedFromReady(ctx context.Context, id string) (bool, error) {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.TaskID != id || binding.ExecutionID == "" {
		return false, nil
	}
	rows, err := s.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: id, Descending: true, Limit: 1})
	if err != nil {
		return false, fmt.Errorf("read dispatch run entry: %w", err)
	}
	if len(rows) == 0 {
		return false, nil
	}
	// A subsequent lifecycle edge supersedes the dispatch entry as evidence.
	audit := rows[0].ActionAudit
	return audit != nil && audit.Event == taskaudit.WorkEvent &&
		audit.RunEntry == poolRunEntry(binding.ExecutionID) &&
		audit.ClaimedFrom == string(model.TaskStatusReadyForImplementation), nil
}
