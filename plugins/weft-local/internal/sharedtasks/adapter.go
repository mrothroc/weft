// Package sharedtasks wires the local TaskService internals into the
// sharedhandlers/tasks shared handler. Plugins share the lifecycle pipeline
// while retaining their own authorization, prerequisite, and provenance policies.
//
// TaskService.Claim and TaskService.Complete delegate here. Local prerequisite
// gating remains at claim time; completion provenance is a separate optional
// shared-handler policy owned by each plugin.
package sharedtasks

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedadapter"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	"wefthq.dev/weft/plugins/weft-local/serviceapi"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// LocalDeps groups the concrete local stores + collaborators the adapter
// translates into the shared-handler interfaces. LifecycleStore is required
// for writes; TaskStore is its optional read fallback. Policy closures are
// optional by contract: nil skips that policy. A nil TransitionCheck falls
// back to the raw state-machine, and missing process dependencies fall back to
// the legacy claimable-status map.
type LocalDeps struct {
	// ImplementationEntryCheck gates actual implementation entry, including
	// escalation reopen. Unlike claim hooks, missing wiring fails closed.
	ImplementationEntryCheck func(context.Context, *model.Task) error
	// TaskStore is the read fallback used when LifecycleStore is absent. That
	// preserves TaskService's historical "read first, then report unsupported
	// lifecycle write" behavior for partially-wired service tests.
	TaskStore            storage.TaskStore
	LifecycleStore       storage.TaskLifecycleStore
	StatusLogStore       storage.StatusLogStore
	WorkLogStore         storage.WorkLogStore
	AgentStore           storage.AgentStore
	ReleaseClaimApproval taskaudit.ApprovalPair
	ProjectStore         storage.ProjectStore
	ProcessResolver      *process.ProcessResolver
	// DesignCheck is an optional legacy claim hook. nil = no design enforcement.
	DesignCheck func(task *model.Task, force bool) error
	// TransitionCheck mirrors internal/service.TaskService.CheckTransition
	// so transition validation in the shared handler runs the exact same
	// orchestrator-bound logic (release_in_progress, etc.) as
	// TaskService.Claim. Complete does not run this claim-time check.
	// When nil, the adapter falls back to the
	// raw process state-machine — useful for unit tests, NOT for
	// production wiring.
	TransitionCheck func(ctx context.Context, task *model.Task, to model.TaskStatus) error
	// PrerequisiteCheck is the plugin-owned primer prerequisite policy
	// hook. It mirrors
	// internal/service.PrerequisitePolicy.CheckPrerequisites via a closure
	// so this package does not import internal/service and recreate the cycle
	// that prevents TaskService.Claim from delegating here. The result DTO
	// lives in the leaf serviceapi package. nil = no prerequisite enforcement (preserves
	// the pre-existing behavior so callers that have not migrated still work).
	//
	// Composition with DesignCheck: both are evaluated in IsClaimable. If
	// DesignCheck rejects (legacy path), PrerequisiteCheck is not called.
	// If DesignCheck passes (or is nil), PrerequisiteCheck runs and can
	// independently veto with structured primer requirements that
	// callers render in operator diagnostics.
	PrerequisiteCheck func(ctx context.Context, task *model.Task, force bool) (serviceapi.PrerequisiteResult, error)
	// ClaimAuthorshipCheck classifies whether the claimant preserves the
	// approved design's recorded authorship. It is a closure for the same
	// import-hygiene reason as PrerequisiteCheck: the predicate and its SDLC
	// contract stay plugin-owned while the shared handler sees only plain
	// Allow/Outcome/Reason fields. nil = skip for callers, including cloud
	// implementations vendoring the shared package, that have not wired it yet.
	ClaimAuthorshipCheck func(ctx context.Context, task *model.Task, claimant string, waiver shared.ClaimWaiver) (serviceapi.ClaimAuthorshipResult, error)
	// Note: the work-session BEGIN collaborator is NOT in LocalDeps. It is reached via the
	// wired TaskService's WorkSessions() accessor at the plugin caller's
	// session-begin call site. This keeps the
	// adapter package free of session-shaped fields it does not itself
	// consume — only the actual session-begin caller needs to know about
	// WorkSessionService.
	// EscalationStore backs the shared resolve_escalation pipeline. When
	// nil, ResolveEscalation calls on the returned handler fail with
	// ErrInvalid (no sink wired). Production wires this to the daemon's
	// sqlite escalation.Store via the EscalationProvider interface
	// surface.
	EscalationStore EscalationStore
	// ResolutionPublisher (optional) emits resolution events for cloud
	// worker resume. nil = no-op (publish is best-effort regardless).
	ResolutionPublisher escalation.ResolutionPublisher
}

// EscalationStore is the local-side persistence surface the adapter
// wraps. Declared as a narrow interface (subset of escalation.Store)
// so unit tests can satisfy it without spinning up sqlite. Production
// wires the concrete *escalation.Store from internal/daemon/escalation.
type EscalationStore interface {
	GetEscalation(ctx context.Context, id string) (*escalation.Escalation, error)
	ResolveEscalation(ctx context.Context, id, answer, resolvedBy string) (*escalation.Escalation, error)
}

// New builds a shared-handler-backed adapter using local stores. The
// returned Handler is safe for concurrent use; each call resolves the
// per-task process on the fly.
func New(d LocalDeps) *shared.Handler {
	h := &shared.Handler{
		Store:                    &localStore{tasks: d.TaskStore, lifecycle: d.LifecycleStore, releaseClaimApproval: d.ReleaseClaimApproval},
		Auth:                     localAuthorizer{},
		Process:                  &localProcess{deps: d},
		Audit:                    localAudit{statusLog: d.StatusLogStore, workLog: d.WorkLogStore},
		Agents:                   localAgents{store: d.AgentStore},
		RequireAgentRegistration: true,
		Now:                      time.Now,
	}
	_, h.AtomicClaimHistory = d.LifecycleStore.(storage.AuditedTaskLifecycleStore)
	if d.EscalationStore != nil {
		h.Escalations = &localEscalationSink{store: d.EscalationStore}
	}
	if d.ResolutionPublisher != nil {
		h.Publisher = &localResolutionPublisher{inner: d.ResolutionPublisher}
	}
	if d.ImplementationEntryCheck != nil {
		h.ImplementationEntry = shared.ImplementationEntryCheck(func(ctx context.Context, task *shared.Task) error {
			err := d.ImplementationEntryCheck(ctx, ToModelTask(task))
			if errors.Is(err, model.ErrInvalid) {
				return fmt.Errorf("%w: %w", shared.ErrInvalid, err)
			}
			return err
		})
	}
	if d.ClaimAuthorshipCheck != nil {
		h.ClaimAuthorship = &localClaimAuthorshipAdapter{check: d.ClaimAuthorshipCheck}
	}
	return h
}

// localClaimAuthorshipAdapter is the only seam where plugin-owned evidence
// collection meets the dependency-neutral shared handler. Keeping the check
// behind a closure lets internal/service import this package for delegation
// without this package importing internal/service in return.
type localClaimAuthorshipAdapter struct {
	check func(ctx context.Context, task *model.Task, claimant string, waiver shared.ClaimWaiver) (serviceapi.ClaimAuthorshipResult, error)
}

func (a *localClaimAuthorshipAdapter) CheckClaimAuthorship(ctx context.Context, task *shared.Task, claimant string, waiver shared.ClaimWaiver) (shared.ClaimAuthorshipResult, error) {
	res, err := a.check(ctx, ToModelTask(task), claimant, waiver)
	if err != nil {
		return shared.ClaimAuthorshipResult{}, wrapStorageErr(err)
	}
	return shared.ClaimAuthorshipResult{
		Allow:   res.Allow,
		Outcome: res.Outcome,
		Reason:  res.Reason,
	}, nil
}

// ToModelTask translates a shared.Task back to model.Task. The
// MCP tool layer consumes model.Task; the conversion is cheap and only
// preserves the lifecycle subset the shared handler tracks. Body fields
// (title, description) round-trip through Title only — non-lifecycle
// metadata is left to GetTask reads against the underlying store.
func ToModelTask(t *shared.Task) *model.Task {
	if t == nil {
		return nil
	}
	return &model.Task{
		ID:          t.ID,
		Title:       t.Title,
		ProjectID:   t.ProjectID,
		ReleaseID:   t.ReleaseID,
		Status:      model.TaskStatus(t.Status),
		ClaimedBy:   t.ClaimedBy,
		AssignedTo:  t.AssignedTo,
		LockedBy:    t.LockedBy,
		ClaimedAt:   t.ClaimedAt,
		CompletedAt: t.CompletedAt,
		UpdatedAt:   t.UpdatedAt,
	}
}

// FromModelTask is the inverse translation used by the local store
// adapter.
func FromModelTask(t *model.Task) *shared.Task {
	if t == nil {
		return nil
	}
	return &shared.Task{
		ID:          t.ID,
		Title:       t.Title,
		ProjectID:   t.ProjectID,
		ReleaseID:   t.ReleaseID,
		Status:      shared.Status(t.Status),
		ClaimedBy:   t.ClaimedBy,
		AssignedTo:  t.AssignedTo,
		LockedBy:    t.LockedBy,
		ClaimedAt:   t.ClaimedAt,
		CompletedAt: t.CompletedAt,
		UpdatedAt:   t.UpdatedAt,
	}
}

// ---- TaskStore adapter --------------------------------------------------

type localStore struct {
	tasks                storage.TaskStore
	lifecycle            storage.TaskLifecycleStore
	releaseClaimApproval taskaudit.ApprovalPair
}

func (s *localStore) GetTask(ctx context.Context, id string) (*shared.Task, error) {
	if s.lifecycle == nil {
		if s.tasks == nil {
			return nil, fmt.Errorf("task lifecycle reads are unsupported by this store: %w", shared.ErrInvalid)
		}
		t, err := s.tasks.GetTask(ctx, id)
		if err != nil {
			return nil, wrapStorageErr(err)
		}
		return FromModelTask(t), nil
	}
	t, err := s.lifecycle.GetTask(ctx, id)
	if err != nil {
		return nil, wrapStorageErr(err)
	}
	return FromModelTask(t), nil
}

func (s *localStore) UpdateLifecycle(ctx context.Context, id string, patch shared.LifecyclePatch) (*shared.Task, error) {
	if s.lifecycle == nil {
		return nil, fmt.Errorf("task lifecycle updates are unsupported by this store: %w", shared.ErrInvalid)
	}
	if err := validateLifecycleStatus(patch); err != nil {
		return nil, err
	}
	update := patchToLocal(patch)
	t, err := s.lifecycle.UpdateTaskLifecycle(ctx, id, update)
	if err != nil {
		return nil, wrapStorageErr(err)
	}
	return FromModelTask(t), nil
}

func (s *localStore) UpdateLifecycleWithAudit(ctx context.Context, id string, patch shared.LifecyclePatch) (*shared.Task, error) {
	store, ok := s.lifecycle.(storage.AuditedTaskLifecycleStore)
	if !ok {
		return nil, fmt.Errorf("atomic lifecycle history is unsupported: %w", shared.ErrCapabilityUnavailable)
	}
	if err := validateLifecycleStatus(patch); err != nil {
		return nil, err
	}
	update := patchToLocal(patch)
	update.audit.Release.Approval = s.releaseClaimApproval
	task, err := store.UpdateTaskLifecycleWithAudit(ctx, id, update)
	if err != nil {
		return nil, wrapStorageErr(err)
	}
	return FromModelTask(task), nil
}

// validateLifecycleStatus fails closed on an explicitly-empty status. A nil
// Status means "no change"; a non-nil empty string is a malformed write that
// no process declares, so it is refused with shared.ErrInvalid rather than
// silently persisted as the zero model.TaskStatus.
func validateLifecycleStatus(patch shared.LifecyclePatch) error {
	if patch.Status != nil && *patch.Status == "" {
		return fmt.Errorf("lifecycle status must not be empty: %w", shared.ErrInvalid)
	}
	return nil
}

// patchToLocal translates the neutral LifecyclePatch into the local
// taskLifecycleUpdate interface. We construct a private struct implementing
// storage.TaskLifecycleUpdate inline so the adapter does not depend on
// internal/service's private taskLifecycleUpdate type.
type localPatch struct {
	status            *model.TaskStatus
	claimedBy         *string
	assignedTo        *string
	claimedAt         **time.Time
	completedAt       **time.Time
	expectedUpdatedAt *time.Time
	audit             storage.TaskLifecycleAudit
}

func (p localPatch) LifecycleAudit() storage.TaskLifecycleAudit { return p.audit }

func (p localPatch) Status() *model.TaskStatus     { return p.status }
func (p localPatch) ClaimedBy() *string            { return p.claimedBy }
func (p localPatch) ClaimedAt() **time.Time        { return p.claimedAt }
func (p localPatch) CompletedAt() **time.Time      { return p.completedAt }
func (p localPatch) AssignedTo() *string           { return p.assignedTo }
func (p localPatch) ExpectedUpdatedAt() *time.Time { return p.expectedUpdatedAt }

func patchToLocal(p shared.LifecyclePatch) localPatch {
	out := localPatch{
		claimedBy:         p.ClaimedBy,
		assignedTo:        p.AssignedTo,
		expectedUpdatedAt: p.ExpectedUpdatedAt,
		audit:             storage.TaskLifecycleAudit{WriteStatusHistory: p.WriteStatusHistory, ChangedBy: p.ChangedBy, ChangeReason: p.ChangeReason, StatusHistoryRecorded: p.StatusHistoryRecorded},
	}
	if p.Status != nil {
		s := model.TaskStatus(*p.Status)
		out.status = &s
	}
	if p.ClaimedAt.Set {
		v := p.ClaimedAt.Value
		out.claimedAt = &v
	}
	if p.CompletedAt.Set {
		v := p.CompletedAt.Value
		out.completedAt = &v
	}
	return out
}

var taskSentinels = sharedadapter.Sentinels{
	NotFound:  shared.ErrNotFound,
	Conflict:  shared.ErrConflict,
	Invalid:   shared.ErrInvalid,
	Forbidden: shared.ErrForbidden,
}

// wrapStorageErr delegates internal/model sentinel translation to the
// shared adapter so the handler can render consistent guidance.
func wrapStorageErr(err error) error {
	var release *taskpolicy.ReleaseStateMismatch
	if errors.As(err, &release) {
		return fmt.Errorf("%w: %w", shared.ErrInvalid, err)
	}
	return sharedadapter.WrapModelErr(err, taskSentinels)
}

// ---- Authorizer adapter -------------------------------------------------

// localAuthorizer implements the production weft-local ownership policy:
//   - claim has no ownership precondition.
//   - complete requires claimed_by == actor.AgentID OR coordinator
//     override (taskpolicy.CanOverrideClaimOwner).
//   - complete additionally rejects when LockedBy is held by a different
//     worker runtime (mirrors checkCompletionLock at
//     internal/service/tasks.go:146-157).
type localAuthorizer struct{}

func (localAuthorizer) AuthorizeTask(_ context.Context, op shared.Operation, actor shared.Actor, task *shared.Task) error {
	if op != shared.OpComplete {
		return nil
	}
	if !taskpolicy.CanOverrideClaimOwner(task.ClaimedBy, actor.AgentID) {
		if shared.IsStaleEmptyClaim(task) {
			return shared.StaleEmptyClaimError(task.ID, task.Status, shared.ErrForbidden)
		}
		return fmt.Errorf("task %s is claimed by %q, not %q: %w",
			task.ID, task.ClaimedBy, actor.AgentID, shared.ErrForbidden)
	}
	if task.LockedBy != "" && task.LockedBy != actor.AgentID {
		return fmt.Errorf(
			"task %s is locked by worker runtime %q — completion is managed by the gate pipeline. "+
				"Your job is to produce the work; exit cleanly and the worker will evaluate gates and complete the task: %w",
			task.ID, task.LockedBy, shared.ErrForbidden)
	}
	return nil
}

// ---- ProcessResolver adapter --------------------------------------------

type localProcess struct {
	deps LocalDeps
}

// legacyClaimable is the claimable set used when no process resolver is
// wired; it matches shared.DefaultProcessResolver.IsClaimable.
var legacyClaimable = map[shared.Status]bool{
	shared.StatusTodo:                   true,
	shared.StatusReadyForImplementation: true,
	shared.StatusNeedsDesign:            true,
}

func (p *localProcess) ValidateTransition(ctx context.Context, current *shared.Task, to shared.Status) error {
	// Prefer the TransitionCheck closure when wired: it routes through
	// TaskService.checkTransition, which fires the orchestrator
	// preconditions (release_in_progress, etc.) that the e2e dogfood
	// canary relies on. Falls back to state-machine-only validation when
	// the closure is nil (legacy unit-test paths).
	if p.deps.TransitionCheck != nil {
		modelTask := ToModelTask(current)
		if err := p.deps.TransitionCheck(ctx, modelTask, model.TaskStatus(to)); err != nil {
			return wrapStorageErr(err)
		}
		return nil
	}

	rp, err := p.resolve(ctx, current)
	if err != nil {
		return err
	}
	if rp != nil {
		if !rp.StateMachine.IsLegalTransition(string(current.Status), string(to)) {
			return fmt.Errorf("cannot transition from %q to %q in process %q: %w",
				current.Status, to, rp.Definition.Name, shared.ErrInvalid)
		}
		return nil
	}
	return nil
}

// unclaimableUnderProcess names the resolved process's own claimable states,
// sorted, so the refusal never points a custom process at the default SDLC
// list.
func unclaimableUnderProcess(status shared.Status, processName string, claimable map[string]bool) error {
	states := slices.Sorted(maps.Keys(claimable))
	if len(states) == 0 {
		return fmt.Errorf("cannot claim task in status %q; process %q declares no claimable states: %w",
			status, processName, shared.ErrInvalid)
	}
	quoted := make([]string, len(states))
	for i, state := range states {
		quoted[i] = strconv.Quote(state)
	}
	allowed := quoted[0]
	switch n := len(quoted); {
	case n == 2:
		allowed = quoted[0] + " or " + quoted[1]
	case n > 2:
		allowed = strings.Join(quoted[:n-1], ", ") + ", or " + quoted[n-1]
	}
	return fmt.Errorf("cannot claim task in status %q; process %q allows claiming only from %s: %w",
		status, processName, allowed, shared.ErrInvalid)
}

func (p *localProcess) IsClaimable(ctx context.Context, current *shared.Task) (bool, error) {
	// Translate once: both claim-time policy hooks below consume
	// *model.Task. Done up front so we don't pay a per-policy conversion.
	// nil guard: ToModelTask returns nil for nil input — the policy checks
	// gate on their respective deps being non-nil, never on the task being
	// non-nil (the shared handler validates that before calling IsClaimable).
	var modelTask *model.Task
	if p.deps.DesignCheck != nil || p.deps.PrerequisiteCheck != nil {
		modelTask = ToModelTask(current)
	}

	rp, err := p.resolve(ctx, current)
	if err != nil {
		return false, err
	}
	// TaskService historically rejects status before invoking its
	// prerequisite policy. Preserve that ordering so an unrelated primer
	// finding cannot mask the primary non-claimable-state diagnosis.
	if rp == nil {
		if !legacyClaimable[current.Status] {
			return false, fmt.Errorf(
				"cannot claim task in status %q; must be \"todo\", \"ready_for_implementation\", or \"needs_design\": %w",
				current.Status, shared.ErrInvalid,
			)
		}
	} else if claimable := rp.Definition.ClaimableStates(); !claimable[string(current.Status)] {
		return false, unclaimableUnderProcess(current.Status, rp.Definition.Name, claimable)
	}

	// The plugin-owned primer prerequisite policy runs after status
	// claimability, matching TaskService's original lane. The structured
	// (MayBegin, RequiredPrimers, Reason) result is what callers need
	// to render machine-actionable operator diagnostics. Running the new path
	// before the legacy DesignCheck ensures the richer error wins when
	// both policies would reject the same task — the legacy
	// DesignCheck's plain-string error would otherwise mask the
	// structured primer list. Force=false matches the MCP boundary
	// contract (CLI --force flows through Transition/Update, not Claim).
	if p.deps.PrerequisiteCheck != nil {
		result, err := p.deps.PrerequisiteCheck(ctx, modelTask, false)
		if err != nil {
			return false, fmt.Errorf("%w: prerequisite policy error: %s",
				shared.ErrInvalid, err.Error())
		}
		if !result.MayBegin {
			if result.Refusal != nil {
				return false, fmt.Errorf("%w: %w (required primers: %s)",
					shared.ErrInvalid, result.Refusal, formatPrimerRefs(result.RequiredPrimers))
			}
			return false, fmt.Errorf("%w: %s (required primers: %s)",
				shared.ErrInvalid, result.Reason, formatPrimerRefs(result.RequiredPrimers))
		}
	}

	// Legacy design enforcement (kept for backward compat until task 394804
	// retires it). Runs second so PrerequisiteCheck's structured rejection
	// wins when both would block. If PrerequisiteCheck is unwired (older
	// callers), this still enforces single-policy needs_design blocking.
	if p.deps.DesignCheck != nil {
		if err := p.deps.DesignCheck(modelTask, false); err != nil {
			// CheckClaimable returns model.ErrInvalid on rejection. Wrap
			// as ErrInvalid so the handler renders consistent guidance.
			return false, fmt.Errorf("%w: %s", shared.ErrInvalid, err.Error())
		}
	}

	return true, nil
}

// formatPrimerRefs renders a []serviceapi.PrimerRef as a human-readable list
// embedded in an error message. Format: "type1(state1), type2(state2)".
// Empty slice yields "none" so the error message remains grammatical even
// in the degenerate case (a policy that returns MayBegin=false with an
// empty RequiredPrimers list — currently disallowed by the
// PrerequisiteResult contract, but guarded for defense in depth).
func formatPrimerRefs(refs []serviceapi.PrimerRef) string {
	if len(refs) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(refs))
	for _, r := range refs {
		parts = append(parts, fmt.Sprintf("%s(%s)", r.Type, r.State))
	}
	return strings.Join(parts, ", ")
}

func (p *localProcess) CompletionTarget(ctx context.Context, current *shared.Task) (shared.Status, error) {
	rp, err := p.resolve(ctx, current)
	if err != nil {
		return "", err
	}
	if rp == nil {
		return shared.StatusCompleted, nil
	}
	// A successful completion targets ONLY a success-kind terminal. The
	// definition is consulted through TerminalStates, which groups
	// success-kind terminals before failure-kind ones and orders each group
	// by declared terminal_order then name, so the first legal success-kind
	// terminal is the deterministic choice.
	//
	// Two failures are refused rather than absorbed: landing a successful
	// completion on a failure-kind terminal would report success where the
	// process declared failure, and falling back to a bare "completed" when
	// no terminal is legal would treat an unevaluable completion as a pass.
	for _, tState := range rp.Definition.TerminalStates() {
		if rp.Definition.States[tState].TerminalKind != process.TerminalKindSuccess {
			continue
		}
		if rp.StateMachine.IsLegalTransition(string(current.Status), tState) {
			return shared.Status(tState), nil
		}
	}
	return "", fmt.Errorf("cannot complete task in status %q: process %q declares no success terminal reachable from that state: %w", current.Status, rp.Definition.Name, shared.ErrInvalid)
}

func (p *localProcess) resolve(ctx context.Context, current *shared.Task) (*process.ResolvedProcess, error) {
	// A caller that never wired a resolver keeps the legacy default: the
	// static claimable map and a bare "completed" completion. That is the
	// production TaskService wiring, which has no ProcessResolver, so a nil
	// resolver is the documented legitimate default, not an error. This
	// matches TaskService.resolveProcessForTask.
	if p.deps.ProcessResolver == nil || p.deps.ProjectStore == nil {
		return nil, nil
	}
	project, err := p.deps.ProjectStore.GetProject(ctx, current.ProjectID)
	if err != nil {
		// A wired resolver that cannot read the owning project cannot
		// evaluate the process. Propagate rather than swallowing: the
		// caller must not treat an unevaluable completion as a pass.
		return nil, fmt.Errorf("looking up project %s for process resolution: %w", current.ProjectID, err)
	}
	rp, err := p.deps.ProcessResolver.Resolve(project.ProcessName)
	if err != nil {
		return nil, fmt.Errorf("resolving process %q for project %s: %w", project.ProcessName, project.ID, err)
	}
	return rp, nil
}

// ---- AuditSink adapter --------------------------------------------------

type localAudit struct {
	statusLog storage.StatusLogStore
	workLog   storage.WorkLogStore
}

func (a localAudit) RecordStatus(ctx context.Context, taskID string, from shared.Status, to shared.Status, by string, reason string) error {
	if a.statusLog == nil {
		return fmt.Errorf("status history store is absent: %w", shared.ErrCapabilityUnavailable)
	}
	_, err := a.statusLog.CreateStatusTransition(ctx, model.CreateStatusTransition{
		TaskID:     taskID,
		FromStatus: string(from),
		ToStatus:   string(to),
		ChangedBy:  by,
		Reason:     reason,
	})
	return err
}

func (a localAudit) RecordWork(ctx context.Context, taskID, agentID, event, summary string) error {
	if a.workLog == nil {
		return fmt.Errorf("work log store is absent: %w", shared.ErrCapabilityUnavailable)
	}
	if event == "escalation_resolved" {
		// SQLite's work_logs event_type constraint has no escalation event.
		// Do not attempt a write that can never succeed or widen persistence
		// here: the atomic status-history row is the durable reopen record.
		return fmt.Errorf("escalation work-log events are unsupported: %w", shared.ErrCapabilityUnavailable)
	}
	_, err := a.workLog.CreateWorkLog(ctx, model.CreateWorkLog{
		TaskID:    taskID,
		AgentName: agentID,
		EventType: event,
		Summary:   summary,
	})
	return err
}

// ---- AgentSink adapter --------------------------------------------------

type localAgents struct {
	store storage.AgentStore
}

func (a localAgents) EnsureAgent(ctx context.Context, agentID string) error {
	if a.store == nil {
		return nil
	}
	_, err := a.store.GetOrCreateAgent(ctx, agentID)
	return err
}

func (a localAgents) IncrementCompleted(ctx context.Context, agentID string) error {
	if a.store == nil {
		return nil
	}
	return a.store.IncrementAgentTasksCompleted(ctx, agentID)
}

// ---- EscalationSink adapter ---------------------------------------------

// localEscalationSink translates between the neutral shared.Resolution
// envelope and the local sqlite *escalation.Escalation type. The
// underlying store (internal/daemon/escalation.Store) already exposes
// GetEscalation + ResolveEscalation with the right semantics; this
// wrapper is pure translation + sentinel-error wrapping so the handler
// sees ErrNotFound / ErrInvalid uniformly.
type localEscalationSink struct {
	store EscalationStore
}

func (s *localEscalationSink) GetEscalation(ctx context.Context, id string) (*shared.Resolution, error) {
	esc, err := s.store.GetEscalation(ctx, id)
	if err != nil {
		return nil, wrapEscalationErr(err)
	}
	return escalationToShared(esc), nil
}

func (s *localEscalationSink) ResolveEscalation(ctx context.Context, id, answer, resolvedBy string) (*shared.Resolution, error) {
	// resolvedBy is persisted in the underlying escalation row; the store is
	// the source of truth and escalationToShared reads it back into the
	// neutral envelope (no envelope-only stamping that could diverge from the
	// durable row on reread/restart).
	esc, err := s.store.ResolveEscalation(ctx, id, answer, resolvedBy)
	if err != nil {
		return nil, wrapEscalationErr(err)
	}
	return escalationToShared(esc), nil
}

// escalationToShared converts the local sqlite type to the neutral
// shared.Resolution. ResolvedAt is preserved as a *time.Time so the
// handler can distinguish resolved-vs-pending without re-fetching.
func escalationToShared(e *escalation.Escalation) *shared.Resolution {
	if e == nil {
		return nil
	}
	status := "pending"
	if e.ResolvedAt != nil {
		status = "resolved"
	}
	return &shared.Resolution{
		ID:         e.ID,
		TaskID:     e.TaskID,
		Status:     status,
		Question:   e.Question,
		Answer:     e.Answer,
		ResolvedBy: e.ResolvedBy,
		ResolvedAt: e.ResolvedAt,
		Metadata:   e.Metadata,
	}
}

// wrapEscalationErr preserves historical not-found classification and maps
// native owner mutation refusals into the shared handler's sentinel vocabulary.
func wrapEscalationErr(err error) error {
	if errors.Is(err, escalation.ErrNotFound) {
		return fmt.Errorf("%w: %s", shared.ErrNotFound, err.Error())
	}
	return wrapStorageErr(err)
}

// ---- ResolutionPublisher adapter ----------------------------------------

// localResolutionPublisher adapts between the shared.ResolutionEvent
// used by the sharedhandlers and the escalation.ResolutionEvent used
// by the daemon protocol. Both types carry identical fields; this thin
// wrapper exists so the shared handler stays decoupled from the daemon
// package boundary.
type localResolutionPublisher struct {
	inner escalation.ResolutionPublisher
}

func (p *localResolutionPublisher) PublishResolution(ctx context.Context, msg shared.ResolutionEvent) error {
	return p.inner.PublishResolution(ctx, escalation.ResolutionEvent{
		TaskID:       msg.TaskID,
		EscalationID: msg.EscalationID,
		Answer:       msg.Answer,
		Question:     msg.Question,
		Metadata:     msg.Metadata,
	})
}
