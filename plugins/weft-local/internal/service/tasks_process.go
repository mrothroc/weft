package service

import (
	"context"
	"fmt"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// TransitionDecision holds the result of a transition request.
type TransitionDecision struct {
	Allow  bool
	Reason string
	Hint   string
}

// StateMachine abstracts state machine transition validation.
type StateMachine interface {
	IsLegalTransition(from, to string) bool
}

// Orchestrator abstracts the process orchestrator for transition evaluation.
type Orchestrator interface {
	RequestTransition(ctx context.Context, task *model.Task, toStatus string) (*TransitionDecision, error)
}

// BatchProcessLookup is the project-aware process resolver consulted by
// BatchUpdate. Implementations encapsulate per-project process resolution.
type BatchProcessLookup interface {
	IsValidStatus(ctx context.Context, projectID string, status string) (allowed bool, resolved bool)
	IsLegalTransition(ctx context.Context, projectID string, from, to string) (allowed bool, resolved bool)
}

// WithStateMachine sets the process state machine for transition validation.
func WithStateMachine(sm StateMachine) TaskServiceOption {
	return func(s *TaskService) { s.deps.Process.StateMachine = sm }
}

// WithOrchestrator sets the process orchestrator for full transition
// evaluation.
func WithOrchestrator(orch Orchestrator) TaskServiceOption {
	return func(s *TaskService) { s.deps.Process.Orchestrator = orch }
}

// WithBatchProcessLookup configures the project-aware process lookup consulted
// by BatchUpdate.
func WithBatchProcessLookup(lookup BatchProcessLookup) TaskServiceOption {
	return func(s *TaskService) { s.deps.Process.BatchProcessLookup = lookup }
}

// WithProcessResolver sets the process resolver for per-project process
// selection.
func WithProcessResolver(pr *process.ProcessResolver) TaskServiceOption {
	return func(s *TaskService) { s.deps.Process.ProcessResolver = pr }
}

// WithProjectStore sets the project store for looking up project metadata
// during task operations.
func WithProjectStore(ps storage.ProjectStore) TaskServiceOption {
	return func(s *TaskService) { s.deps.Process.ProjectStore = ps }
}

// PreconditionEvaluator reports whether a status transition is refused by the
// declared preconditions of the active process definition. It is a narrow,
// caller-supplied port: the service never imports the precondition registry
// or names an SDLC check. A nil evaluator means the caller did not opt in;
// checkTransitionPreconditions must skip evaluation entirely in that case, not
// treat absence as a denial. A wired evaluator must fail closed for the
// checks it runs (see runtimeinit.NewPreconditionRegistry).
type PreconditionEvaluator func(ctx context.Context, task *model.Task, fromStatus, toStatus model.TaskStatus) error

// WithPreconditionEvaluator sets the evaluator for persisted status edges.
func WithPreconditionEvaluator(eval PreconditionEvaluator) TaskServiceOption {
	return func(s *TaskService) { s.precondEval = eval }
}

func (s *TaskService) evaluateBoundTransition(ctx context.Context, task *model.Task, to model.TaskStatus) error {
	if s.precondEval == nil {
		return nil
	}
	return s.precondEval(ctx, task, task.Status, to)
}

// MatchingPreconditionChecks returns the check names bound to the exact
// from/to edge, in declaration order. It is pure data filtering with no
// dependency on any registry or store, so it can be tested and used inside
// the service package without creating an import cycle: the caller that
// builds a PreconditionEvaluator (which does need the registry) calls this
// helper to select which checks apply to the edge it was asked to evaluate.
func MatchingPreconditionChecks(bindings []process.PreconditionBinding, from, to string) []string {
	var names []string
	for _, b := range bindings {
		if b.From == from && b.To == to {
			names = append(names, b.Check)
		}
	}
	return names
}

// ProjectProcessNameForTask returns the owning project's configured process for
// the given task. An empty string means the project has no explicit process.
func (s *TaskService) ProjectProcessNameForTask(ctx context.Context, taskID string) (string, error) {
	task, err := s.deps.CRUD.Store.GetTask(ctx, taskID)
	if err != nil {
		return "", err
	}
	if task.ProjectID == "" || s.deps.Process.ProjectStore == nil {
		return "", nil
	}
	project, err := s.deps.Process.ProjectStore.GetProject(ctx, task.ProjectID)
	if err != nil {
		return "", err
	}
	return project.ProcessName, nil
}

// resolveProcessForTask resolves the process definition for a task by looking
// up its project's process_name. Returns nil if no ProcessResolver is
// configured.
func (s *TaskService) resolveProcessForTask(ctx context.Context, task *model.Task) (*process.ResolvedProcess, error) {
	if s.deps.Process.ProcessResolver == nil || s.deps.Process.ProjectStore == nil {
		return nil, nil
	}
	project, err := s.deps.Process.ProjectStore.GetProject(ctx, task.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("looking up project %s for process resolution: %w", task.ProjectID, err)
	}
	rp, err := s.deps.Process.ProcessResolver.Resolve(project.ProcessName)
	if err != nil {
		return nil, fmt.Errorf("resolving process %q for project %s: %w", project.ProcessName, project.ID, err)
	}
	return rp, nil
}

// isValidStatus checks whether a status string is valid for the given task's
// process. If no ProcessResolver is configured, falls back to the static status
// set.
func (s *TaskService) isValidStatus(ctx context.Context, task *model.Task, status model.TaskStatus) bool {
	rp, err := s.resolveProcessForTask(ctx, task)
	if err != nil {
		s.logger.Warn("process resolution failed, falling back to legacy status validation",
			"task_id", task.ID, "project_id", task.ProjectID, "error", err)
		return validStatuses[status]
	}
	if rp == nil {
		return validStatuses[status]
	}
	state, ok := rp.Definition.States[string(status)]
	// A declared execution route is not a persisted status, even when a
	// project-aware definition makes that name reachable to the runner.
	return ok && state.StatusProjection == ""
}

// isValidTransition checks whether a status transition is allowed.
func (s *TaskService) isValidTransition(from, to model.TaskStatus) bool {
	if s.deps.Process.StateMachine != nil {
		return s.deps.Process.StateMachine.IsLegalTransition(string(from), string(to))
	}
	return ValidTransition(from, to)
}

// checkTransition evaluates whether a status transition is allowed.
func (s *TaskService) checkTransition(ctx context.Context, task *model.Task, toStatus model.TaskStatus) error {
	rp, err := s.resolveProcessForTask(ctx, task)
	if err != nil {
		// Process resolution is authoritative when configured. Falling back to
		// the static lifecycle after a resolver error can admit an edge that the
		// project's process intentionally excludes.
		return err
	}
	if rp != nil {
		if !rp.StateMachine.IsLegalTransition(string(task.Status), string(toStatus)) {
			return fmt.Errorf("cannot transition from %q to %q in process %q: %w",
				task.Status, toStatus, rp.Definition.Name, model.ErrInvalid)
		}
	}
	if s.deps.Process.Orchestrator != nil {
		decision, err := s.deps.Process.Orchestrator.RequestTransition(ctx, task, string(toStatus))
		if err != nil {
			return fmt.Errorf("orchestrator error: %w", err)
		}
		if !decision.Allow {
			return fmt.Errorf("%s: %w", decision.Reason, model.ErrInvalid)
		}
		if decision.Hint != "" {
			s.logger.Info("transition hint", "task_id", task.ID, "to_status", toStatus, "hint", decision.Hint)
		}
		return nil
	}
	if rp != nil {
		// The resolved state machine already admitted the edge. Do not apply the
		// unrelated static fallback lifecycle on top of a project process.
		return nil
	}
	if !s.isValidTransition(task.Status, toStatus) {
		return fmt.Errorf("cannot transition from %q to %q; %s: %w",
			task.Status, toStatus, s.validTransitionMessage(task.Status), model.ErrInvalid)
	}
	return nil
}

// CheckTransition is the public surface of checkTransition for callers that
// need to validate a status transition without applying it.
func (s *TaskService) CheckTransition(ctx context.Context, task *model.Task, toStatus model.TaskStatus) error {
	return s.checkTransition(ctx, task, toStatus)
}

// validTransitionMessage returns a human-readable message for valid
// transitions.
func (s *TaskService) validTransitionMessage(from model.TaskStatus) string {
	return ValidTransitionMessage(from)
}

// TaskUpdatePolicyFactory constructs a status-edge evaluator over a transaction's store.
type TaskUpdatePolicyFactory func(storage.Store) PreconditionEvaluator

// WithUpdateAndTransitionPolicyFactory configures policy reads for combined
// updates and other mutations that explicitly bind their transaction policies.
func WithUpdateAndTransitionPolicyFactory(factory TaskUpdatePolicyFactory) TaskServiceOption {
	return func(s *TaskService) { s.updatePolicyFactory = factory }
}
