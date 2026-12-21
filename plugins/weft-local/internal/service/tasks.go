package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service/batchupdate"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

// TaskService provides business logic for task operations.
// It owns validation and delegates persistence to the store.
// Key behavior: automatic management of CompletedAt when status
// transitions to or from "completed", and audit logging of all
// status transitions via the StatusLogStore.
type TaskService struct {
	requireLifecycleAudit  bool
	inTransaction          storage.Store
	deps                   TaskServiceDeps
	logger                 *slog.Logger
	enforceClaimAuthorship bool
	// precondEval is the optional, caller-supplied port for evaluating a
	// process definition's declared precondition bindings. nil means the
	// caller did not opt in; see PreconditionEvaluator in tasks_process.go.
	precondEval             PreconditionEvaluator
	updatePolicyFactory     TaskUpdatePolicyFactory
	workflowDefinitions     ProcessDefinitionLookup
	completionDefinitions   CompletionDefinitionLookup
	executionPrecondEval    ExecutionPreconditionEvaluator
	executionPrecondFactory func(storage.Store) ExecutionPreconditionEvaluator
	// escalationPause, when set, is the store port that commits an escalation
	// pause atomically with the task's queue-row terminal transition. Only the
	// local worker backend opts in: its pauses end a queue lease, so leaving the
	// row non-terminal reintroduces the leaked-lease defect. Interactive
	// escalation surfaces (e.g. the daemon lifecycle) pause tasks that hold no
	// queue lease and deliberately leave this nil.
	escalationPause storage.EscalationPauseStore
}

// TaskServiceOption configures optional behavior for TaskService.
type TaskServiceOption func(*TaskService)

// NewTaskService creates a new TaskService from explicit dependency groups.
func NewTaskService(deps TaskServiceDeps, opts ...TaskServiceOption) *TaskService {
	svc := &TaskService{
		deps:                  deps,
		logger:                slog.Default(),
		completionDefinitions: completionDefinitionsFromStore(deps),
	}
	for _, o := range opts {
		o(svc)
	}
	return svc
}

// WithEscalationPauseStore opts this task service into the atomic escalation
// pause: a pause commits the task status, its status history, and the task's
// queue-row terminal transition in one transaction. Callers that do not end a
// queue lease must NOT set it.
func WithEscalationPauseStore(store storage.EscalationPauseStore) TaskServiceOption {
	return func(s *TaskService) { s.escalationPause = store }
}

// List returns tasks matching the given filter.
func (s *TaskService) List(ctx context.Context, filter storage.TaskFilter) ([]model.Task, error) {
	return s.deps.CRUD.Store.ListTasks(ctx, filter)
}

// CountReleaseTasksByStatus summarizes the full release independently of a task list.
func (s *TaskService) CountReleaseTasksByStatus(ctx context.Context, releaseID string) (map[model.TaskStatus]int, error) {
	return s.deps.CRUD.Store.CountReleaseTasksByStatus(ctx, releaseID)
}

// Get returns a single task by ID.
func (s *TaskService) Get(ctx context.Context, id string) (*model.Task, error) {
	return s.deps.CRUD.Store.GetTask(ctx, id)
}

// GetTask returns a single task by ID through the lifecycle read path.
func (s *TaskService) GetTask(ctx context.Context, id string) (*model.Task, error) {
	return s.getTaskForLifecycle(ctx, id)
}

// validPriorities defines the accepted priority values.
var validPriorities = map[string]bool{
	"critical": true,
	"high":     true,
	"medium":   true,
	"low":      true,
}

// validStatuses defines the accepted status values.
// This map is derived from AllStatuses() in status.go.
var validStatuses map[model.TaskStatus]bool

func init() {
	validStatuses = make(map[model.TaskStatus]bool, len(allStatuses))
	for _, s := range allStatuses {
		validStatuses[s] = true
	}
}

// createOptions holds per-call Create behavior toggles.
type createOptions struct {
	skipDefaultBacklog bool
	wsjf               TaskWSJFEdit
	importedWSJF       *model.TaskWSJF
	importedRecord     *time.Time
	releaseAddition    taskpolicy.ReleaseAdditionApproval
}

// CreateOption customizes a single Create call.
type CreateOption func(*createOptions)

// WithoutDefaultBacklogResolution disables the project-only default-Backlog
// journey resolution for a single Create. It is used by bulk/interchange import,
// which must reproduce the source graph faithfully (a journey-less task in the
// envelope stays journey-less) rather than synthesizing a default hierarchy that
// has no counterpart in the source. Interactive `tasks create` does NOT pass
// this, so the trap-closing default still applies there.
func WithoutDefaultBacklogResolution() CreateOption {
	return func(o *createOptions) { o.skipDefaultBacklog = true }
}

// WithImportedTaskRecord restores a task as history in the interchange import
// transaction. This option is private to Go callers.
func WithImportedTaskRecord(completedAt *time.Time) CreateOption {
	return func(o *createOptions) {
		var stamp time.Time
		if completedAt != nil {
			stamp = *completedAt
		}
		o.importedRecord = &stamp
	}
}

// Create validates input and creates a new task.
// Returns model.ErrInvalid if project_id or title is empty, or if priority
// is non-empty but not one of critical/high/medium/low.
func (s *TaskService) Create(ctx context.Context, p model.CreateTask, opts ...CreateOption) (*model.Task, error) {
	var cfg createOptions
	for _, opt := range opts {
		opt(&cfg)
	}
	if err := validateCreateTaskFields(p, cfg.importedRecord != nil); err != nil {
		return nil, err
	}
	if err := cfg.applyWSJF(&p); err != nil {
		return nil, err
	}
	pair, err := cfg.releaseAddition.Normalize()
	if err != nil {
		return nil, err
	}
	if cfg.importedRecord != nil || (!hasReleaseDestination(&p.ReleaseID) && pair.ApprovedBy == "") {
		return s.createTask(ctx, p, cfg, pair)
	}
	var task *model.Task
	err = s.releaseAdditionTransaction(ctx, func(bound *TaskService) error {
		var err error
		task, err = bound.createTask(ctx, p, cfg, pair)
		return err
	})
	if err != nil {
		return nil, err
	}
	return task, nil
}

func (s *TaskService) createTask(ctx context.Context, p model.CreateTask, cfg createOptions, pair taskaudit.ApprovalPair) (*model.Task, error) {
	if cfg.importedRecord == nil {
		if err := s.checkTaskReleaseAddition(ctx, "", &p.ReleaseID, pair); err != nil {
			return nil, err
		}
	}
	// Resolve hierarchy from the supplied journey before validating project_id,
	// so a journey-only create can derive its epic and project. A journey
	// uniquely determines its owning project via journey -> epic -> project, so
	// callers need not repeat project_id when they name a journey.
	if p.JourneyID != "" && s.deps.Process.JourneyStore != nil {
		journey, err := s.deps.Process.JourneyStore.GetJourney(ctx, p.JourneyID)
		if err != nil {
			return nil, fmt.Errorf("journey %s: %w", p.JourneyID, model.ErrNotFound)
		}
		// Auto-populate EpicID from the journey's parent epic when not set.
		if p.EpicID == "" {
			p.EpicID = journey.EpicID
		}
		// Resolve the journey's owning project via journey -> epic -> project so
		// it can be derived (when project_id is absent) or cross-validated
		// (when project_id is supplied). This chain is NOT total: an epic-less
		// journey (epic_id NULL) has no owning project, so it is skipped here —
		// there is nothing to derive from or cross-validate against, and such a
		// journey does not constrain a supplied project_id.
		if journey.EpicID != "" && s.deps.Process.EpicStore != nil {
			epic, err := s.deps.Process.EpicStore.GetEpic(ctx, journey.EpicID)
			if err != nil {
				// Preserve the store's error class: a missing epic already
				// wraps model.ErrNotFound, while transport/context failures
				// stay classifiable instead of being masked as not-found.
				return nil, fmt.Errorf("deriving project from epic %s of journey %s: %w", journey.EpicID, p.JourneyID, err)
			}
			switch {
			case p.ProjectID == "":
				// Derive the owning project when project_id was not supplied.
				p.ProjectID = epic.ProjectID
			case p.ProjectID != epic.ProjectID:
				// Both project_id and journey_id were supplied but disagree: the
				// journey's epic belongs to a different project. Reject rather
				// than persist an inconsistent hierarchy where task.project_id
				// is not the project that owns task.journey_id.
				return nil, fmt.Errorf("project_id %s does not match project %s that owns journey %s (via epic %s); drop project_id or pass the correct value: %w", p.ProjectID, epic.ProjectID, p.JourneyID, journey.EpicID, model.ErrInvalid)
			}
		}
		// The journey->epic->project chain is not total: an epic-less journey
		// has no project to derive. When project_id was ALSO omitted, report the
		// real reason instead of the generic "project_id is required" below (the
		// misleading message this derivation exists to eliminate), so the caller
		// knows it must supply project_id explicitly for this particular journey.
		// When project_id WAS supplied, an epic-less journey does not constrain
		// it, so the create proceeds.
		if p.ProjectID == "" && journey.EpicID == "" {
			return nil, fmt.Errorf("journey %s has no epic, so its project cannot be derived; provide project_id explicitly: %w", p.JourneyID, model.ErrInvalid)
		}
	}

	// project_id must be present or derivable (from a journey's epic, above).
	if p.ProjectID == "" {
		return nil, fmt.Errorf("project_id is required: %w", model.ErrInvalid)
	}

	// After hierarchy linking, if the task still has no journey it would export
	// journey-less and be silently dropped as unsupported on cloud migrate.
	// Resolve-or-create the project's default "Backlog" journey (and epic) and
	// attach the task, mirroring the cloud store's default-hierarchy behavior so
	// the two stores agree. This runs independently of the linker branch above so
	// a project-only create is always journey-attached regardless of which
	// hierarchy path ran. ProjectID is guaranteed non-empty by the validation
	// above; an explicitly supplied EpicID is respected (epic_id is independently
	// settable). Interchange import passes WithoutDefaultBacklogResolution to
	// reproduce the wire faithfully instead of synthesizing a journey.
	if p.JourneyID == "" && !cfg.skipDefaultBacklog && s.deps.Process.DefaultBacklog != nil {
		res, err := s.deps.Process.DefaultBacklog.EnsureDefaultBacklog(ctx, p.ProjectID)
		if err != nil {
			return nil, fmt.Errorf("resolving default backlog journey for project %s: %w", p.ProjectID, err)
		}
		p.JourneyID = res.JourneyID
		if p.EpicID == "" {
			p.EpicID = res.EpicID
		}
	}

	if cfg.importedRecord != nil {
		store, ok := s.deps.CRUD.Store.(storage.HistoricalTaskStore)
		if !ok {
			return nil, fmt.Errorf("historical task requires an import transaction: %w", model.ErrInvalid)
		}
		return store.CreateHistoricalTask(ctx, p, *cfg.importedRecord)
	}
	if p.NeedsDesign {
		p.Status = string(model.TaskStatusNeedsDesign)
	}
	task, err := s.deps.CRUD.Store.CreateTask(ctx, p)
	if err != nil {
		return nil, err
	}

	if p.NeedsDesign {
		_ = s.taskAuditor().logTransition(ctx, task.ID, model.TaskStatusTodo, model.TaskStatusNeedsDesign, model.SystemAgentID, "flagged at creation by planner")
	}

	if err := s.recordReleaseAddition(ctx, task, "create", "", pair); err != nil {
		return nil, err
	}
	return task, nil
}

// Delete removes a task by ID.
func (s *TaskService) Delete(ctx context.Context, id string) error {
	return s.deps.CRUD.Store.DeleteTask(ctx, id)
}

// BatchUpdate applies an update to all tasks matching the filter.
// Returns model.ErrInvalid if the filter or update is empty.
// When force is false and the update includes a status change, the method
// validates legality and bound preconditions for each changing row before
// writing any of them. Force skips transition policy; storage invariants apply.
// needs_design is a convenience boolean for plan-review setup:
// true maps to status=needs_design; false maps to status=todo.
//
// Validation/normalization/collection/apply lives in the shared
// internal/service/batchupdate package. This method assembles
// plugin-specific adapters (model and storage types, the optional
// BatchProcessLookup that provides parity with the host's
// processResolver) and delegates to batchupdate.Run. Both call sites
// share the algorithm so they cannot drift again.
//
// Plugin-only fields Description and AcceptanceCriteria are explicitly
// rejected up front via the runner's UnsupportedFields hook — the
// batch storage path silently drops them, so the runner trips a clear
// error before any lifecycle mutation. Single-task Update should be
// used for description/acceptance_criteria changes instead.
func (s *TaskService) BatchUpdate(ctx context.Context, filter model.BatchTaskFilter, update model.BatchTaskUpdate, force bool) (int, error) {
	neutralFilter := batchupdate.Filter{
		ProjectID: filter.ProjectID,
		ReleaseID: filter.ReleaseID,
		Status:    string(filter.Status),
		IDs:       filter.IDs,
	}
	neutralUpdate := toBatchNeutralUpdate(update)
	run := func(bound *TaskService) (int, error) {
		adapter := bound.newBatchAdapter()
		adapter.releaseID = update.ReleaseID
		return batchupdate.Run(ctx, adapter.deps, neutralFilter, neutralUpdate, force)
	}
	if hasReleaseDestination(update.ReleaseID) {
		var count int
		err := s.releaseAdditionTransaction(ctx, func(bound *TaskService) error {
			var err error
			count, err = run(bound.bindAdmittedPolicies())
			return err
		})
		if err != nil {
			return 0, err
		}
		return count, nil
	}
	statusChanges := update.Status != nil || update.NeedsDesign != nil
	companionData := update.ReleaseID != nil || update.Priority != nil || update.AssignedTo != nil || update.EstimatedHours != nil
	if !statusChanges {
		return run(s)
	}
	if s.inTransaction != nil {
		return run(s.bindAdmittedPolicies())
	}
	if !companionData {
		return run(s)
	}
	if s.deps.Audit.Progress == nil {
		return 0, fmt.Errorf("batch status and data update requires transactional storage: %w", model.ErrInvalid)
	}
	var count int
	err := s.auditTransaction(ctx, func(tx storage.Store) error {
		var err error
		count, err = run(s.InTransaction(tx).bindAdmittedPolicies())
		return err
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

// Plugin BatchUpdate adapters and neutral-shape converters live in
// tasks_batch_adapter.go to keep this file under the 1000-line cap.

// Claim assigns a task to an agent, transitioning it to "claimed" status.
// The task must be in "todo" or "ready_for_implementation" status.
// Returns model.ErrInvalid if agentID is empty or the task is not claimable.
// Returns model.ErrConflict if the task is already claimed.
func (s *TaskService) Claim(ctx context.Context, taskID, agentID string, opts ...ClaimOption) (*model.Task, error) {
	return taskLifecycleOperation(s, ctx, taskID, "claim", func(bound *TaskService) (*model.Task, error) { return bound.claim(ctx, taskID, agentID, opts...) })
}
func (s *TaskService) claim(ctx context.Context, taskID, agentID string, opts ...ClaimOption) (*model.Task, error) {
	// Reject empty OR whitespace-only agent_id and persist the trimmed value.
	// The in_progress/claimed lifecycle invariants trim claimed_by, so a
	// whitespace claim would be treated as empty and re-create the stale
	// empty-agent claim trap — a claim no completer/releaser could
	// match. Trimming here makes the persisted claim match later comparisons.
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return nil, fmt.Errorf("agent_id is required: %w", model.ErrInvalid)
	}
	cfg := claimOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	approval, err := cfg.releaseWaiver.normalize()
	if err != nil {
		return nil, err
	}
	task, authorship, err := s.claimThroughSharedHandler(ctx, taskID, agentID, cfg.waiver, approval)
	if cfg.receipt != nil {
		cfg.receipt.Authorship = authorship
	}
	return task, err
}

// Release unclaims a task, reverting it to "todo" status.
//
// Ownership: a non-empty claim requires owner-or-coordinator match. An
// empty/whitespace claim in an active (non-initial, non-terminal) state is a
// stale claim recoverable by any agent without force (stale empty-agent
// claim recovery);
// an empty claim on an initial/terminal state is a normal unclaimed task and is
// not releasable except via coordinator override.
// Returns model.ErrInvalid if the task is not in a releasable (claimed) state.
// Returns model.ErrForbidden if the agent does not match a non-empty claim.
func (s *TaskService) Release(ctx context.Context, taskID, agentID, reason string) (*model.Task, error) {
	return taskLifecycleOperation(s, ctx, taskID, "release", func(bound *TaskService) (*model.Task, error) { return bound.release(ctx, taskID, agentID, reason) })
}
func (s *TaskService) release(ctx context.Context, taskID, agentID, reason string) (*model.Task, error) {
	current, err := s.getTaskForLifecycle(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if current.Status == model.TaskStatusNeedsDesign {
		if strings.TrimSpace(current.ClaimedBy) != "" {
			return nil, fmt.Errorf("task %s cannot be released in needs_design: %w%s", taskID, model.ErrInvalid, s.releaseAdvice(ctx, current, agentID))
		}
		return nil, fmt.Errorf("task %s is in needs_design and is not claimed; it cannot be released. To proceed without a design, clear it via tasks update with design_cleared_by and design_cleared_reason, or store and approve a design: %w",
			taskID, model.ErrInvalid)
	}

	// Ownership gate with coordinator override and stale-claim recovery carve-out.
	//
	//   - Non-empty claim: a legitimately-held task. Owner-or-coordinator match applies.
	//
	//   - Empty/whitespace claim: no legitimate owner. A task in an ACTIVE
	//     (non-initial, non-terminal) state with an empty claim is a STALE claim
	//     recoverable by ANY agent without force. An empty claim on the process
	//     INITIAL state (todo) or a TERMINAL state (completed/cancelled) is a
	//     NORMAL unclaimed task and is not releasable by a non-coordinator.
	if strings.TrimSpace(current.ClaimedBy) != "" {
		if !taskpolicy.CanOverrideClaimOwner(current.ClaimedBy, agentID) {
			return nil, fmt.Errorf("task %s is claimed by %q, not %q: %w%s",
				taskID, current.ClaimedBy, agentID, &TaskOwnerMismatch{TaskID: taskID}, s.releaseAdvice(ctx, current, agentID))
		}
	} else if !isRecoverableStaleClaim(current) && !taskpolicy.IsCoordinatorOverride(agentID) {
		return nil, fmt.Errorf("cannot release task %s: task is not claimed: %w",
			taskID, model.ErrInvalid)
	}

	// Revert to todo, clear claimed_by and claimed_at.
	patch := clearClaimPatch(model.TaskStatusTodo, current.Status, current.UpdatedAt)
	var recorded bool
	patch.audit = storage.TaskLifecycleAudit{ChangedBy: agentID, ChangeReason: &reason, StatusHistoryRecorded: &recorded}
	result, err := s.updateTaskLifecycle(ctx, taskID, patch)
	if err != nil {
		return nil, err
	}

	// Log the status transition.
	if !recorded {
		if err := s.taskAuditor().logTransition(ctx, taskID, current.Status, model.TaskStatusTodo, agentID, reason); err != nil && s.requireLifecycleAudit {
			return nil, err
		}
	}

	// Create work log entry.
	if err := s.taskAuditor().logWorkEvent(ctx, taskID, agentID, model.WorkLogEventRelease, reason); err != nil && s.requireLifecycleAudit {
		return nil, err
	}

	return result, nil
}

// isRecoverableStaleClaim reports whether a task with an EMPTY claimed_by is
// in an active (non-initial, non-terminal) state — i.e. the stale
// empty-agent claim trap. Such a task is recoverable via Release by any agent.
// An empty claim on the process initial state (todo) or a terminal state
// (completed/cancelled) is a NORMAL unclaimed task, not a stale claim.
//
// The plugin does not yet have per-project process resolution, so this uses
// the SDLC fallback: claimed and in_progress are the active/owned states.
func isRecoverableStaleClaim(task *model.Task) bool {
	return task.Status == model.TaskStatusClaimed || task.Status == model.TaskStatusInProgress
}

// needsDesignExitAllowedWithoutClear reports whether leaving needs_design
// for the given target status is a legitimate outcome that does NOT require
// an explicit design-clear: design_ready is the sanctioned design
// store/review path, and escalated/cancelled are non-implementation
// outcomes. Any other target (todo, claimed, in_progress, ...) is treated
// as clearing the design requirement and must be explicitly audited.
func needsDesignExitAllowedWithoutClear(target model.TaskStatus) bool {
	switch target {
	case model.TaskStatusDesignReady, model.TaskStatusEscalated, model.TaskStatusCancelled:
		return true
	default:
		return false
	}
}

func (s *TaskService) checkTransitionPreconditions(ctx context.Context, current *model.Task, target model.TaskStatus, statusChanged bool, cfg taskMutationPolicy) error {
	if !s.isValidStatus(ctx, current, target) {
		return fmt.Errorf("invalid status %q for this project's process: %w", target, model.ErrInvalid)
	}
	if cfg.force {
		return nil
	}
	if !statusChanged {
		if cfg.executionCheck != nil {
			return cfg.executionCheck(ctx, current)
		}
		return nil
	}
	ctx = taskpolicy.WithReleaseClaimApproval(ctx, cfg.release.Approval)
	if err := s.checkTransition(ctx, current, target); err != nil {
		return err
	}
	var preconditionErr error
	if cfg.executionCheck != nil {
		preconditionErr = cfg.executionCheck(ctx, current)
	} else {
		preconditionErr = s.evaluateBoundTransition(ctx, current, target)
	}
	if preconditionErr != nil {
		return preconditionErr
	}
	return s.checkDesignClearGuard(current, target, cfg)
}

func (cfg taskMutationPolicy) hasDesignClear() bool {
	return strings.TrimSpace(cfg.designClearedBy) != "" && strings.TrimSpace(cfg.designClearedReason) != ""
}

// checkDesignClearGuard enforces that a task leaving needs_design toward an
// implementation status carries an explicit audited design-clear decision
// (who+why). It returns model.ErrInvalid with actionable guidance otherwise.
// force callers (and the import-replay path, which forces) bypass this guard.
func (s *TaskService) checkDesignClearGuard(current *model.Task, target model.TaskStatus, cfg taskMutationPolicy) error {
	if current.Status != model.TaskStatusNeedsDesign {
		return nil
	}
	if needsDesignExitAllowedWithoutClear(target) {
		return nil
	}
	if !cfg.hasDesignClear() {
		return fmt.Errorf(
			"task %s is in needs_design; a generic update cannot clear a design requirement. "+
				"Either store and approve a design (designs store, then designs review) to proceed via the design path, "+
				"or, if no design is required, clear it explicitly by supplying design_cleared_by and design_cleared_reason: %w",
			current.ID, model.ErrInvalid)
	}
	if target != model.TaskStatusTodo {
		return fmt.Errorf(
			"task %s: an audited design clear returns the task to todo (claim it afterward), not %q: %w",
			current.ID, target, model.ErrInvalid)
	}
	return nil
}

// recordTransitionAudit writes the status-transition audit entry for a
// completed lifecycle transition. For an explicit, audited design clear
// (leaving needs_design with TaskDesignClear) the audit write is
// AUTHORITATIVE: the recorded actor is the design-clear actor, the reason
// encodes who+why, and a failed write rolls the task back to needs_design
// and is returned to the caller. For every other transition the audit is
// best-effort, preserving existing behavior. RequireAudit instead joins the
// caller transaction and propagates history errors to its owner for rollback.
func (s *TaskService) recordTransitionAudit(ctx context.Context, id string, from, to model.TaskStatus, priorUpdatedAt time.Time, cfg taskMutationPolicy, reason string) error {
	if cfg.requireAudit {
		if cfg.skipAudit || s.inTransaction == nil || s.deps.Audit.StatusLog == nil {
			return fmt.Errorf("required_audit_transaction_and_store_required: %w", model.ErrInvalid)
		}
		actor := cfg.changedBy
		if actor == "" {
			actor = model.SystemAgentID
		}
		if from == model.TaskStatusNeedsDesign && !cfg.force && strings.TrimSpace(cfg.designClearedBy) != "" {
			actor = strings.TrimSpace(cfg.designClearedBy)
			reason = taskaudit.DesignClearReasonPrefix + strings.TrimSpace(cfg.designClearedReason)
		}
		_, err := s.deps.Audit.StatusLog.CreateStatusTransition(ctx, model.CreateStatusTransition{
			TaskID: id, FromStatus: string(from), ToStatus: string(to), ChangedBy: actor, Reason: reason,
		})
		return err
	}
	if cfg.skipAudit {
		return nil
	}
	changedBy := cfg.changedBy
	if changedBy == "" {
		changedBy = model.SystemAgentID
	}
	isDesignClear := from == model.TaskStatusNeedsDesign && !cfg.force && strings.TrimSpace(cfg.designClearedBy) != ""
	if !isDesignClear {
		_ = s.taskAuditor().logTransition(ctx, id, from, to, changedBy, reason)
		return nil
	}
	// A design clear MUST be durably auditable. Without a status-log store the
	// clear cannot be recorded, so it cannot be authorized — allowing it would
	// silently reopen the bypass. Roll the lifecycle status back to needs_design.
	if s.deps.Audit.StatusLog == nil {
		if rbErr := s.rollbackToNeedsDesign(ctx, id, to, priorUpdatedAt); rbErr != nil {
			return fmt.Errorf("design clear requires an audit store but none is configured, and rollback to needs_design also failed: %w", rbErr)
		}
		return fmt.Errorf("design clear requires an audit store but none is configured; transition rolled back to needs_design: %w", model.ErrInvalid)
	}
	clearReason := taskaudit.DesignClearReasonPrefix + strings.TrimSpace(cfg.designClearedReason)
	if _, err := s.deps.Audit.StatusLog.CreateStatusTransition(ctx, model.CreateStatusTransition{
		TaskID:     id,
		FromStatus: string(from),
		ToStatus:   string(to),
		ChangedBy:  strings.TrimSpace(cfg.designClearedBy),
		Reason:     clearReason,
	}); err != nil {
		// Authoritative audit failed: roll the lifecycle status back to
		// needs_design so an unaudited clear can never persist.
		if rbErr := s.rollbackToNeedsDesign(ctx, id, to, priorUpdatedAt); rbErr != nil {
			return fmt.Errorf("design-clear audit write failed (%v) and rollback to needs_design also failed: %w", err, rbErr)
		}
		return fmt.Errorf("design-clear audit write failed; transition rolled back to needs_design: %w", err)
	}
	return nil
}

// rollbackToNeedsDesign reverts a task that was just transitioned to `from` back
// to needs_design. It is used by the authoritative design-clear path when the
// audit cannot be durably recorded, so an unaudited clear can never persist.
// priorUpdatedAt is the post-transition UpdatedAt used as the optimistic-
// concurrency expectation for the revert write.
func (s *TaskService) rollbackToNeedsDesign(ctx context.Context, id string, from model.TaskStatus, priorUpdatedAt time.Time) error {
	_, err := s.updateTaskLifecycle(ctx, id, transitionLifecyclePatch(model.TaskStatusNeedsDesign, from, priorUpdatedAt, "", nil))
	return err
}

// LogProgress records a progress update for a task.
// The task must be owned by the given agent in a work or design stage.
// Progress is status-neutral; workflow entry owns lifecycle transitions.
// Returns model.ErrInvalid if the task is not in an owned work session,
// or if percentage is outside 0-100.
// Returns model.ErrForbidden if the agent does not match claimed_by.
func (s *TaskService) LogProgress(ctx context.Context, taskID, agentID string, percentage int, notes string) (*model.Task, error) {
	return taskLifecycleOperation(s, ctx, taskID, "progress", func(bound *TaskService) (*model.Task, error) {
		return bound.logProgress(ctx, taskID, agentID, percentage, notes)
	})
}
func (s *TaskService) logProgress(ctx context.Context, taskID, agentID string, percentage int, notes string) (*model.Task, error) {
	// Validate percentage.
	if percentage < 0 || percentage > 100 {
		return nil, fmt.Errorf("percentage must be 0-100, got %d: %w", percentage, model.ErrInvalid)
	}

	current, err := s.getTaskForLifecycle(ctx, taskID)
	if err != nil {
		return nil, err
	}

	// Progress is status-neutral throughout an owned work session.
	if !workflowProgressStatus(current.Status) {
		return nil, fmt.Errorf("cannot log progress on task in status %q; must be an owned work or design stage: %w",
			current.Status, model.ErrInvalid)
	}

	// A stale empty-claim task cannot accept progress: there
	// is no owner to validate against, and keeping it in_progress would
	// violate the non-empty-claimed_by lifecycle invariant downstream. Point
	// the caller at the recovery path (release then re-claim).
	if strings.TrimSpace(current.ClaimedBy) == "" {
		return nil, fmt.Errorf("cannot log progress on task %s: it has a stale (empty) claim — release it then re-claim before logging progress: %w",
			taskID, model.ErrInvalid)
	}

	// Validate the agent matches.
	if current.ClaimedBy != agentID {
		return nil, fmt.Errorf("task %s is claimed by %q, not %q: %w",
			taskID, current.ClaimedBy, agentID, &TaskOwnerMismatch{TaskID: taskID})
	}

	// Store progress entry.
	if s.deps.Audit.Progress != nil {
		_, err = s.deps.Audit.Progress.CreateTaskProgress(ctx, model.CreateTaskProgress{
			TaskID:     taskID,
			Percentage: percentage,
			Notes:      notes,
		})
		if err != nil {
			return nil, fmt.Errorf("storing progress: %w", err)
		}
	}

	// Create work log entry.
	summary := fmt.Sprintf("%d%% complete", percentage)
	if notes != "" {
		summary = fmt.Sprintf("%d%% complete: %s", percentage, notes)
	}
	_ = s.taskAuditor().logWorkEvent(ctx, taskID, agentID, model.WorkLogEventProgress, summary)

	// Always re-fetch to get freshest state.
	result, err := s.getTaskForLifecycle(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("re-fetching task: %w", err)
	}
	return result, nil
}

// Complete finishes owned work at its process success terminal.
// Bound preconditions for the selected edge run after owner authorization.
// A retry by the recorded completing actor acknowledges the same terminal.
// Resolves the process success target, sets completed_at, clears claimed_by/claimed_at,
// and increments the agent's tasks_completed counter.
// Returns model.ErrInvalid if the task is not in a completable status.
// Returns model.ErrForbidden if the agent does not match claimed_by.
func (s *TaskService) Complete(ctx context.Context, taskID, agentID, summary string) (*model.Task, error) {
	return s.CompleteTo(ctx, taskID, agentID, summary, TaskCompletionCommand{})
}

// CompletedByRun returns the run identity recorded on the newest completion
// (claim_end) audit row, or nil when that completion was not a dispatched run.
// Only the latest completion decides: a later manual completion is never
// attributed to an earlier run. The read is a projection only; it never mutates
// the task row.
func (s *TaskService) CompletedByRun(ctx context.Context, taskID string) (*taskaudit.RunCompletion, error) {
	if s.deps.Audit.StatusLog == nil {
		return nil, nil
	}
	rows, err := s.ListTaskStatusHistory(ctx, storage.StatusLogFilter{TaskID: taskID, Descending: true})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.ActionAudit == nil || row.ActionAudit.Event != taskaudit.EndEvent {
			continue
		}
		// The newest completion is authoritative; do not fall back to an older
		// run after a later manual completion.
		return row.ActionAudit.Run, nil
	}
	return nil, nil
}

// ListStatusTransitions returns status transition audit log entries for a task.
func (s *TaskService) ListStatusTransitions(ctx context.Context, filter storage.StatusLogFilter) ([]model.StatusTransition, error) {
	if s.deps.Audit.StatusLog == nil {
		return []model.StatusTransition{}, nil
	}
	return s.deps.Audit.StatusLog.ListStatusTransitions(ctx, filter)
}

// ListTaskStatusHistory includes approval-only entries when the store exposes them.
func (s *TaskService) ListTaskStatusHistory(ctx context.Context, filter storage.StatusLogFilter) ([]model.StatusTransition, error) {
	if reader, ok := s.deps.Audit.StatusLog.(storage.TaskStatusHistoryReader); ok {
		return reader.ListTaskStatusHistory(ctx, filter)
	}
	return s.ListStatusTransitions(ctx, filter)
}

// ListWorkLogs returns work log entries matching the given filter.
func (s *TaskService) ListWorkLogs(ctx context.Context, filter storage.WorkLogFilter) ([]model.WorkLog, error) {
	if s.deps.Audit.WorkLog == nil {
		return []model.WorkLog{}, nil
	}
	return s.deps.Audit.WorkLog.ListWorkLogs(ctx, filter)
}

// ReclaimTimedOutTasks finds tasks where status is "claimed" and claimed_at
// is older than the given timeout, with no recent progress entries that would
// reset the timeout. Such tasks are reverted to "todo" with cleared claim fields.
// Returns the number of tasks reclaimed.

func validateCreateTaskFields(p model.CreateTask, historical bool) error {
	// Cheap field validation first (no store access).
	if p.Title == "" {
		return fmt.Errorf("title is required: %w", model.ErrInvalid)
	}
	if p.Priority != "" && !validPriorities[p.Priority] {
		return fmt.Errorf("invalid priority %q (must be \"critical\", \"high\", \"medium\", or \"low\"): %w", p.Priority, model.ErrInvalid)
	}
	if p.Status != "" && !historical {
		status := model.TaskStatus(p.Status)
		if status == model.TaskStatusCompleted {
			return &taskpolicy.HistoricalCompletionRequiredError{Status: p.Status}
		}
		if status == model.TaskStatusClaimed {
			return fmt.Errorf("cannot create task directly in status %q: %w", p.Status, model.ErrInvalid)
		}
		if !validStatuses[status] {
			return fmt.Errorf("invalid status %q: %w", p.Status, model.ErrInvalid)
		}
	}

	return nil
}

// releaseAdvice never changes the refusal. Read the claim and its evidence
// together, including when lifecycle admission already owns the transaction.
func (s *TaskService) releaseAdvice(ctx context.Context, current *model.Task, agent string) string {
	var advice string
	read := func(tx storage.Store) error {
		task, err := tx.GetTask(ctx, current.ID)
		if err != nil || !task.UpdatedAt.Equal(current.UpdatedAt) || task.ClaimedBy != current.ClaimedBy {
			return nil
		}
		if strings.TrimSpace(task.ClaimedBy) == "" || !sqlite.SettledAdhocClaim(ctx, tx, task) {
			return nil
		}
		quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
		id := quote(task.ID)
		repair := ""
		switch task.Status {
		case model.TaskStatusClaimed, model.TaskStatusInProgress:
			evidence, err := designapproval.EvaluateRequired(ctx, tx, designapproval.PortsFromStore(tx), task.ID)
			if err == nil {
				repair = "release --task-id " + id + " --agent-id " + quote(taskpolicy.CoordinatorAgentID)
				break
			}
			if task.Status != model.TaskStatusClaimed || !errors.Is(err, model.ErrInvalid) || evidence.Rule != "approved_design_required" {
				return nil
			}
			fallthrough
		case model.TaskStatusDesignReady:
			repair = "update --task-id " + id + " --status needs_design --agent-id " + quote(agent)
		case model.TaskStatusNeedsDesign:
		default:
			return nil
		}
		advice = ". The previous ad hoc binding is settled. Stop if ownership changes. "
		if repair != "" {
			advice += "Run `weft tasks " + repair + "`. If it fails, stop. "
		}
		advice += "Follow the rerun instructions from recover-binding for this claim."
		return nil
	}
	if s.inTransaction != nil {
		if err := read(s.inTransaction); err != nil {
			return ""
		}
	} else if store, ok := s.deps.CRUD.Store.(storage.TxStore); !ok || storage.ReadTx(ctx, store, read) != nil {
		return ""
	}
	return advice
}
