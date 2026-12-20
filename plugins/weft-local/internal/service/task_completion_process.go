package service

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

// TaskCompletionCommand optionally selects a success terminal. Nil means infer
// the sole legal candidate; a supplied blank target is invalid. RunCompletion
// carries the completing dispatched run's identity onto the completion audit
// row; it is nil for interactive completion.
type TaskCompletionCommand struct {
	TargetStatus  *string
	RunCompletion *taskaudit.RunCompletion
	// Landed requests the landing-specific dependency recheck before the
	// completion mutation. Only the post-landing settlement path sets it.
	Landed bool
}

// LandedCompletionRefused reports that a landed completion was refused because a
// direct dependency is unfinished. It preserves the blocker ids for the
// status-neutral progress flag the settlement path records.
type LandedCompletionRefused struct {
	TaskID   string
	Blockers []string
}

func (e *LandedCompletionRefused) Error() string {
	return fmt.Sprintf("task %s has unfinished blocking tasks: %s", e.TaskID, strings.Join(e.Blockers, ", "))
}

// CompletionDefinitionLookup must fail closed on lookup errors. It deliberately
// differs from the legacy prerequisite lookup's metadata fallback contract.
type CompletionDefinitionLookup interface {
	CompletionDefinitionForTask(context.Context, *model.Task) (*process.ProcessDefinition, error)
}

// completionDefinitionsFromStore makes active workflow resolution a constructor
// invariant. Store roots are explicit: an unknown root must never be treated as
// permission to skip the on-disk tiers and use the bundled definition.
func completionDefinitionsFromStore(deps TaskServiceDeps) *WorkflowProcessDefinitionLookup {
	root, ok := deps.CRUD.Store.(interface{ WorkflowProjectRoot() string })
	if !ok {
		lookup := NewWorkflowProcessDefinitionLookup(deps.Process.ProjectStore, "")
		lookup.providerErr = fmt.Errorf("completion workflow root unavailable: %w", model.ErrInvalid)
		return lookup
	}
	return NewWorkflowProcessDefinitionLookup(deps.Process.ProjectStore, root.WorkflowProjectRoot())
}

func WithCompletionDefinitions(lookup CompletionDefinitionLookup) TaskServiceOption {
	return func(s *TaskService) { s.completionDefinitions = lookup }
}

// CompleteTo shares Complete's persistence, ownership and audit pipeline.
func (s *TaskService) CompleteTo(ctx context.Context, taskID, agentID, summary string, command TaskCompletionCommand) (*model.Task, error) {
	if command.TargetStatus != nil && strings.TrimSpace(*command.TargetStatus) == "" {
		return nil, fmt.Errorf("target_status must be nonblank: %w", model.ErrInvalid)
	}
	return taskLifecycleOperation(s, ctx, taskID, "complete", func(bound *TaskService) (*model.Task, error) {
		if command.Landed {
			blockers, err := bound.unfinishedImplementationBlockers(ctx, taskID)
			if err != nil {
				return nil, err
			}
			if len(blockers) != 0 {
				return nil, &LandedCompletionRefused{TaskID: taskID, Blockers: blockers}
			}
		}
		return bound.completeThroughSharedHandler(ctx, taskID, agentID, summary, command)
	})
}

// CompletionDefinitionForTask reuses the tiered validated loader but never
// substitutes a default for an unreadable owning project.
func (l *WorkflowProcessDefinitionLookup) CompletionDefinitionForTask(ctx context.Context, task *model.Task) (*process.ProcessDefinition, error) {
	if l == nil || task == nil {
		return nil, fmt.Errorf("completion requires a task: %w", model.ErrInvalid)
	}
	if l.providerErr != nil {
		return nil, l.providerErr
	}
	name := model.TaskProcessName
	if task.ProjectID != "" {
		if l.projects == nil {
			return nil, fmt.Errorf("completion project lookup unavailable: %w", model.ErrInvalid)
		}
		project, err := l.projects.GetProject(ctx, task.ProjectID)
		if err != nil {
			return nil, fmt.Errorf("completion project %s: %w", task.ProjectID, err)
		}
		if project == nil {
			return nil, fmt.Errorf("completion project %s: %w", task.ProjectID, model.ErrNotFound)
		}
		if project.ProcessName != "" {
			name = project.ProcessName
		}
	}
	definition, err := LoadValidatedProcess(ctx, l.projectRoot, name, l.provider)
	if err != nil {
		return nil, err
	}
	return definition.DefinitionCopy(), nil
}

func (s *TaskService) completionDefinition(ctx context.Context, task *model.Task) (*process.ProcessDefinition, error) {
	// Honor the explicitly configured resolver of legacy service embedders, with
	// strict project reads. The constructor installs the store-rooted completion lookup by default.
	if s.deps.Process.ProcessResolver != nil {
		if s.deps.Process.ProjectStore == nil {
			return nil, fmt.Errorf("completion project store unavailable: %w", model.ErrInvalid)
		}
		rp, err := s.resolveProcessForTask(ctx, task)
		if err != nil {
			return nil, err
		}
		if rp == nil {
			return nil, fmt.Errorf("completion process unavailable: %w", model.ErrInvalid)
		}
		return rp.Definition, nil
	}
	if s.completionDefinitions == nil {
		return nil, fmt.Errorf("completion definition lookup unavailable: %w", model.ErrInvalid)
	}
	return s.completionDefinitions.CompletionDefinitionForTask(ctx, task)
}

// SDLC completion is an operation contract over persisted lifecycle roles.
// Stage execution settings, names, gates and route aliases do not revoke it.
func isSDLCCompletionShape(def *process.ProcessDefinition) bool {
	claimed, hasClaimed := def.States["claimed"]
	working, hasWorking := def.States["in_progress"]
	completed, hasCompleted := def.States["completed"]
	return hasClaimed && hasWorking && hasCompleted && !claimed.Terminal && !working.Terminal &&
		claimed.StatusProjection == "" && working.StatusProjection == "" && completed.StatusProjection == "" &&
		completed.Terminal && completed.TerminalKind == process.TerminalKindSuccess
}

type serviceCompletionProcess struct {
	shared.ProcessResolver
	service      *TaskService
	target       *string
	definition   *process.ProcessDefinition
	sdlc         bool
	legalEntries []string
}

func (p *serviceCompletionProcess) refusal(task *shared.Task, reason string, candidates []string, cause error) error {
	name := "unresolved"
	if p.definition != nil {
		name = p.definition.Name
	}
	target := shared.Status("")
	if p.target != nil {
		target = shared.Status(*p.target)
	}
	return &shared.CompletionRefusalError{Reason: reason, TaskID: task.ID, CurrentStatus: task.Status, RequestedTarget: target, ProcessName: name, Candidates: candidates, LegalEntryStates: p.legalEntries, Cause: cause}
}

func (p *serviceCompletionProcess) CompletionEntry(ctx context.Context, task *shared.Task) (shared.CompletionEntry, error) {
	def, err := p.service.completionDefinition(ctx, sharedtasks.ToModelTask(task))
	if err != nil {
		return shared.CompletionEntry{}, p.refusal(task, "process_resolution_unavailable", nil, err)
	}
	if def == nil {
		return shared.CompletionEntry{}, p.refusal(task, "process_resolution_unavailable", nil, nil)
	}
	p.definition = def
	p.sdlc = isSDLCCompletionShape(def)
	p.legalEntries = completionEntryStates(def, p.sdlc)
	state, exists := def.States[string(task.Status)]
	if !exists {
		return shared.CompletionEntry{}, p.refusal(task, "unknown_completion_source", nil, nil)
	}
	if state.StatusProjection != "" {
		return shared.CompletionEntry{ProcessName: def.Name, LegalEntryStates: p.legalEntries}, nil
	}
	if state.Terminal {
		if p.target != nil && *p.target != string(task.Status) {
			return shared.CompletionEntry{}, p.refusal(task, "terminal_target_conflict", nil, nil)
		}
		if state.TerminalKind != process.TerminalKindSuccess || state.StatusProjection != "" {
			return shared.CompletionEntry{}, p.refusal(task, "no_legal_success_terminal", nil, nil)
		}
		return shared.CompletionEntry{Allowed: true, Terminal: true}, nil
	}
	allowed := false
	for _, entry := range p.legalEntries {
		allowed = allowed || entry == string(task.Status)
	}
	return shared.CompletionEntry{Allowed: allowed, ProcessName: def.Name, LegalEntryStates: p.legalEntries}, nil
}

func completionEntryStates(def *process.ProcessDefinition, sdlc bool) []string {
	var entries []string
	for name, state := range def.States {
		if state.Terminal || state.StatusProjection != "" {
			continue
		}
		allowed := name == "claimed" || name == "in_progress"
		if !sdlc {
			allowed = allowed || def.WorkStates()[name]
			for _, source := range def.States {
				allowed = allowed || (source.Claimable && source.ClaimTarget == name)
			}
		}
		if allowed {
			entries = append(entries, name)
		}
	}
	sort.Strings(entries)
	return entries
}

func (p *serviceCompletionProcess) IsClaimable(_ context.Context, task *shared.Task) (bool, error) {
	if p.definition == nil {
		return false, p.refusal(task, "process_resolution_unavailable", nil, nil)
	}
	return p.definition.ClaimableStates()[string(task.Status)], nil
}

func (p *serviceCompletionProcess) CompletionTarget(_ context.Context, task *shared.Task) (shared.Status, error) {
	if p.definition == nil {
		return "", p.refusal(task, "process_resolution_unavailable", nil, nil)
	}
	candidates := completionSuccessCandidates(p.definition, p.sdlc, string(task.Status))
	if p.target != nil {
		for _, candidate := range candidates {
			if candidate == *p.target {
				return shared.Status(candidate), nil
			}
		}
		return "", p.refusal(task, "invalid_completion_target", candidates, nil)
	}
	if len(candidates) == 0 {
		return "", p.refusal(task, "no_legal_success_terminal", candidates, nil)
	}
	if len(candidates) != 1 {
		return "", p.refusal(task, "ambiguous_success_terminal", candidates, nil)
	}
	return shared.Status(candidates[0]), nil
}

type completionAuthorizer struct{ service *TaskService }

func (a completionAuthorizer) AuthorizeTask(ctx context.Context, op shared.Operation, actor shared.Actor, task *shared.Task) error {
	// Keep the existing raw-equality service contract for SDLC live statuses;
	// newly supported custom work states must carry a nonblank live claimant.
	if task.Status != shared.StatusClaimed && task.Status != shared.StatusInProgress && (strings.TrimSpace(task.ClaimedBy) == "" || strings.TrimSpace(actor.AgentID) == "") {
		return fmt.Errorf("task %s: completion requires a live claimant: %w", task.ID, shared.ErrForbidden)
	}
	return (shared.StrictOwnerAuthorizer{}).AuthorizeTask(ctx, op, actor, task)
}

func (a completionAuthorizer) AuthorizeCompletionRetry(ctx context.Context, actor shared.Actor, task *shared.Task) error {
	if strings.TrimSpace(actor.AgentID) == "" || a.service.deps.Audit.StatusLog == nil || task.CompletedAt == nil || task.ClaimedBy != "" || task.ClaimedAt != nil {
		return fmt.Errorf("task %s: completion receipt unavailable: %w", task.ID, shared.ErrForbidden)
	}
	rows, err := a.service.deps.Audit.StatusLog.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID, Descending: true, Limit: 1})
	if err != nil {
		return fmt.Errorf("task %s: reading completion receipt: %w", task.ID, err)
	}
	// Legacy best-effort transitions can leave an older terminal receipt last.
	// It cannot authorize an acknowledgment of a later completion epoch.
	if len(rows) != 1 || rows[0].ChangedAt.Before(*task.CompletedAt) || rows[0].ToStatus != string(task.Status) || rows[0].ChangedBy != actor.AgentID || rows[0].FromStatus == rows[0].ToStatus {
		return fmt.Errorf("task %s: completion receipt does not authorize actor %q: %w", task.ID, actor.AgentID, shared.ErrForbidden)
	}
	// All reads are sequential; in a transaction these use its already-held
	// connection. Outside one, recheck the version after reading the receipt.
	current, err := a.service.getTaskForLifecycle(ctx, task.ID)
	if err != nil {
		return err
	}
	if !current.UpdatedAt.Equal(task.UpdatedAt) {
		return fmt.Errorf("completion retry snapshot changed: %w", shared.ErrConflict)
	}
	return nil
}

func completionSuccessCandidates(def *process.ProcessDefinition, sdlc bool, source string) []string {
	sm := process.NewStateMachine(def)
	var candidates []string
	for _, terminal := range def.TerminalStates() {
		state := def.States[terminal]
		if state.TerminalKind != process.TerminalKindSuccess || state.StatusProjection != "" {
			continue
		}
		legal := sm.IsLegalTransition(source, terminal)
		if sdlc && terminal == string(shared.StatusCompleted) && (source == string(shared.StatusClaimed) || source == string(shared.StatusInProgress)) {
			legal = true
		}
		if legal {
			candidates = append(candidates, terminal)
		}
	}
	sort.Strings(candidates)
	return candidates
}
