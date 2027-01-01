package tasks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

// Handler is the shared claim/complete/resolve_escalation implementation.
// Construct one per process; methods are safe for concurrent use as long
// as the wired dependencies are. All dependencies are required EXCEPT Audit,
// Agents, Escalations, and Publisher, which ordinary operations tolerate as
// nil for test convenience. A WAIVED claim requires Audit because its status
// row is the handoff record. ResolveEscalation requires Escalations to be
// non-nil — the handler returns ErrInvalid up front if it is missing.
type Handler struct {
	// ImplementationEntry is mandatory for actual changes into in_progress.
	// Claim and ordinary completion do not consult this policy.
	ImplementationEntry ImplementationEntryPolicy
	// CompletionInputCheck optionally supplies the caller's argument contract.
	// nil requires task ID, agent ID, and summary. The local TaskService supplies
	// its historical read-first contract instead; status, authorization, and
	// provenance checks always remain in Complete regardless of this hook.
	CompletionInputCheck func(taskID, agentID, summary string) error

	Store       TaskStore
	Auth        Authorizer
	Process     ProcessResolver
	Audit       AuditSink
	Agents      AgentSink
	Escalations EscalationSink
	Publisher   ResolutionPublisher
	// ClaimAuthorship is the design-authorship continuity hook. When non-nil,
	// Claim invokes it after transition validation and BEFORE agent creation or
	// the lifecycle write, so a refusal leaves both task and agent state
	// untouched. An allowed noteworthy outcome is logged and returned because
	// an admitted historical gap or handoff must remain operator-visible.
	//
	// nil preserves the original behavior for cloud adapters and other callers
	// that vendor this shared package before wiring their evidence source.
	ClaimAuthorship ClaimAuthorshipPolicy

	// RequireAgentRegistration preserves weft-local's historical hard-failure
	// semantics for GetOrCreateAgent. Cloud leaves it false and retains the
	// shared handler's best-effort registration behavior.
	RequireAgentRegistration bool

	// AtomicClaimHistory opts a provider into a single admitted claim and history write.
	AtomicClaimHistory bool

	// Provenance is the completion-policy hook: when non-nil, Complete invokes
	// it after auth + status-precondition checks and BEFORE the lifecycle write.
	// A policy rejection blocks completion with ErrInvalid wrapping the policy's
	// self-describing Reason.
	//
	// nil (the default) preserves the original behavior — Complete skips the
	// policy check entirely. Test wiring and cloud-side adapters
	// that haven't migrated continue to work unchanged.
	Provenance CompletionProvenancePolicy

	// Now returns the current time. Tests inject a fixed clock; production
	// wires time.Now. Required (not optional) because Now() == nil would
	// crash on first use; defaulting silently would hide the wiring bug.
	Now func() time.Time
}

// ClaimResult is the structured payload returned by Claim. Callers wrap
// this in their MCP guidance shape (different on local vs cloud) but the
// shared handler is responsible for the underlying values.
type ClaimResult struct {
	Task           *Task
	PreviousStatus Status
	ClaimedAt      time.Time
	AlreadyClaimed bool                    // true when GetTask shows it was already claimed (used for friendly error)
	Authorship     *ClaimAuthorshipSummary `json:"authorship,omitempty"`
}

// CompleteResult is the structured payload returned by Complete.
type CompleteResult struct {
	Task           *Task
	PreviousStatus Status
	CompletedAt    time.Time
	Summary        string
}

// Claim performs the shared claim-task pipeline. Equivalent flow:
//
//  1. Validate args (task_id present; agent_id present).
//  2. GetTask. If missing -> ErrNotFound.
//  3. Authorize claim (tenant scope, lock authority, etc. via Authorizer).
//  4. Reject if already claimed (status in {claimed, in_progress}).
//  5. Reject if !Process.IsClaimable(current) (process-aware claimability,
//     including design-enforcement on local).
//  6. ValidateTransition(current -> claimed) via ProcessResolver.
//  7. Evaluate ClaimAuthorship when wired; rejection leaves task untouched.
//  8. EnsureAgent (best-effort unless RequireAgentRegistration is set).
//  9. UpdateLifecycle with OCC (expected_updated_at = current.UpdatedAt).
//  10. RecordStatus + RecordWork (best-effort except the WAIVED status row).
//
// CRITICAL: task_id-or-id parsing happens HERE (in the shared handler), not
// in the calling MCP layer. The cloud divergence tasks-sb-1 (cloud reads
// only task_id and falls through to "claim next" if id is provided alone)
// is closed by construction: callers normalize their own args before calling
// and pass the resolved task_id into this method.
func (h *Handler) Claim(ctx context.Context, taskID string, actor Actor, opts ...ClaimOption) (*ClaimResult, error) {
	if taskID == "" {
		return nil, fmt.Errorf("task_id is required: %w", ErrInvalid)
	}
	if actor.AgentID == "" {
		return nil, fmt.Errorf("agent_id is required: %w", ErrInvalid)
	}

	cfg := claimOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	waiverActorSet := strings.TrimSpace(cfg.waiver.Actor) != ""
	waiverReasonSet := strings.TrimSpace(cfg.waiver.Reason) != ""
	if waiverActorSet != waiverReasonSet {
		// This validation belongs above the contract: its MATCH branch precedes
		// waiver evaluation, so leaving the check below the hook would silently
		// admit a half-filled waiver whenever the claimant is also the author.
		return nil, fmt.Errorf(
			"design_cleared_by and design_cleared_reason are both required together for a claim waiver: %w",
			ErrInvalid,
		)
	}

	current, err := h.Store.GetTask(ctx, taskID)
	if err != nil {
		return nil, err // adapter wraps to ErrNotFound / etc.
	}
	if current == nil {
		return nil, fmt.Errorf("task %s: %w", taskID, ErrNotFound)
	}

	if err := h.Auth.AuthorizeTask(ctx, OpClaim, actor, current); err != nil {
		return nil, err
	}

	if current.Status == StatusClaimed || current.Status == StatusInProgress {
		if IsStaleEmptyClaim(current) {
			return &ClaimResult{Task: current, PreviousStatus: current.Status, AlreadyClaimed: true},
				StaleEmptyClaimError(taskID, current.Status, ErrConflict)
		}
		return &ClaimResult{Task: current, PreviousStatus: current.Status, AlreadyClaimed: true},
			fmt.Errorf("task %s is already claimed by %q: %w", taskID, current.ClaimedBy, ErrConflict)
	}

	ok, err := h.Process.IsClaimable(ctx, current)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf(
			"cannot claim task in status %q under its process: %w",
			current.Status, ErrInvalid,
		)
	}

	if err := h.Process.ValidateTransition(ctx, current, StatusClaimed); err != nil {
		return nil, err
	}

	// Authorship continuity runs after the ordinary process checks so it cannot
	// disclose design evidence for a claim the caller was never permitted to
	// attempt, and before every mutation so a refusal is side-effect free.
	var authorship *ClaimAuthorshipSummary
	claimWasWaived := false
	if h.ClaimAuthorship != nil {
		res, policyErr := h.ClaimAuthorship.CheckClaimAuthorship(ctx, current, actor.AgentID, cfg.waiver)
		if policyErr != nil {
			return nil, fmt.Errorf("task %s: claim authorship policy error: %w", taskID, policyErr)
		}
		if !res.Allow {
			// Reason is emitted verbatim, with no "task <id>:" prefix of our
			// own. Reason is contractually self-describing (see
			// ClaimAuthorshipResult), and this is the headline error of the
			// authorship mechanism — an operator reading "task X: ... : task X:
			// ..." learns nothing from the repetition and trusts the message
			// less for it.
			return nil, &ClaimAuthorshipDenied{Outcome: res.Outcome, Reason: res.Reason}
		}
		authorship = &ClaimAuthorshipSummary{Outcome: res.Outcome, Reason: res.Reason}
		if res.Outcome != ClaimAuthorshipOutcomeMatch && res.Outcome != ClaimAuthorshipOutcomeNotApplicable {
			slog.Info(
				"task claim admitted with noteworthy design authorship outcome",
				"task_id", taskID,
				"claimant", actor.AgentID,
				"outcome", res.Outcome,
				"reason", res.Reason,
			)
		}
		claimWasWaived = res.Outcome == ClaimAuthorshipOutcomeWaived
		// WAIVED-ONLY FAIL-CLOSED. Do not "fix" the asymmetry between this and
		// the best-effort audit ordinary claims get — the asymmetry is the design.
		//
		// For an ordinary claim the status row is a useful record and losing it
		// costs observability. For a WAIVED claim the status row IS the thing
		// that makes the claim legitimate: ADR 0001 decision 4 permits a handoff
		// only as an AUDITED waiver, never a silent re-claim. An "audited" waiver
		// whose audit silently vanished is an unaudited bypass reporting success.
		// So this one path fails closed and says so, per KB decision
		// fd12fc07-01ab-4d99-ac1b-13b3ec786009: a component that cannot record
		// the thing its judgement rests on must refuse, not proceed quietly.
		//
		// Scoped to WAIVED precisely so the blast radius stays at the waiver
		// path: ordinary claims keep their historical best-effort contract, and
		// the minimal stores that deliberately leave Audit nil are unaffected.
		//
		// ⚠️ AND NOTE WHAT THIS IS *NOT*. It is tempting to read "an absent row
		// is not an absent event" as a reason to make the authorship PREDICATE
		// tolerant of a missing audit sink. It is not, because the predicate
		// never reads audit rows at all — it reads the approved DESIGN row. A nil
		// audit sink therefore cannot make the predicate fail closed on any task,
		// on either plugin. The absent-row hazard lives here, in the waiver's own
		// audit, and nowhere else in this mechanism.
		if claimWasWaived && h.Audit == nil {
			return nil, fmt.Errorf("task %s: audited authorship waiver requires a status audit sink, but the audit sink is missing: %w", taskID, ErrInvalid)
		}
	}

	if h.Agents != nil {
		if err := h.Agents.EnsureAgent(ctx, actor.AgentID); err != nil {
			if h.RequireAgentRegistration {
				return nil, fmt.Errorf("creating agent %s: %w", actor.AgentID, err)
			}
			// best-effort: log + continue. Adapters that need strictness
			// opt into RequireAgentRegistration; cloud retains this default.
			//
			// An earlier code review found that the prior `_ = err`
			// dropped the error silently. Auth misconfig or transient
			// store errors became invisible to operators — claim would
			// still succeed but supervision metrics keyed off the
			// agent record would miss the registration. slog.Warn keeps
			// the best-effort semantics (still continue) while making
			// the failure observable.
			slog.Warn("EnsureAgent failed during task claim; continuing best-effort",
				"task_id", taskID,
				"agent_id", actor.AgentID,
				"error", err,
			)
		}
	}

	now := h.Now()
	nowPtr := &now
	prevStatus := current.Status
	claimed := StatusClaimed
	patch := LifecyclePatch{
		Status:            &claimed,
		ClaimedBy:         &actor.AgentID,
		AssignedTo:        &actor.AgentID,
		ClaimedAt:         TimePatch{Set: true, Value: nowPtr},
		ExpectedUpdatedAt: &current.UpdatedAt,
	}
	statusReason := "task claimed"
	if claimWasWaived {
		statusReason = taskaudit.DesignHandoffReasonPrefix + strings.TrimSpace(cfg.waiver.Actor) +
			taskaudit.HandoffActorReasonSeparator + strings.TrimSpace(cfg.waiver.Reason)
	}
	var updated *Task
	if h.AtomicClaimHistory {
		updated, err = h.updateWithHistoryFrom(ctx, current, taskID, patch, actor.AgentID, statusReason)
	} else {
		updated, err = h.Store.UpdateLifecycle(ctx, taskID, patch)
	}
	if err != nil {
		return nil, err
	}

	if h.Audit != nil {
		if !h.AtomicClaimHistory {
			if err := h.Audit.RecordStatus(ctx, taskID, prevStatus, StatusClaimed, actor.AgentID, statusReason); err != nil {
				// WAIVED-ONLY: the lifecycle mutation has committed, so the handler
				// cannot restore side-effect freedom. Return a hard, explicit partial-
				// application error instead of falsely reporting an audited bypass.
				// Ordinary claims intentionally retain their historical best-effort
				// behavior; widening this would break minimal stores with no audit need.
				if claimWasWaived {
					// Unavailability is NOT exempt here: a waived claim's status row is
					// the handoff's only record, so "the backend cannot store it" is a
					// harder failure than "the write failed", not a softer one.
					return nil, fmt.Errorf("task %s: claim was applied but the audit row was not recorded: %w", taskID, err)
				}
				if errors.Is(err, ErrCapabilityUnavailable) {
					slog.Debug("task claim status transition not recorded: audit capability unavailable",
						"task_id", taskID,
						"from_status", prevStatus,
						"to_status", StatusClaimed,
						"error", err,
					)
				} else {
					slog.Warn("failed to log task claim status transition",
						"task_id", taskID,
						"from_status", prevStatus,
						"to_status", StatusClaimed,
						"error", err,
					)
				}
			}
		}
		if err := h.Audit.RecordWork(ctx, taskID, actor.AgentID, "claim", fmt.Sprintf("task claimed by %s", actor.AgentID)); err != nil {
			// A sink that has no work-log surface at all declares so via
			// ErrCapabilityUnavailable. Warning per claim about a permanent,
			// intended absence trains operators to filter this channel, which is
			// precisely what would hide a genuine dropped write. Debug keeps the
			// per-call fact retrievable without spending the alarm.
			if errors.Is(err, ErrCapabilityUnavailable) {
				slog.Debug("task claim work log not recorded: audit capability unavailable",
					"task_id", taskID,
					"agent_id", actor.AgentID,
					"error", err,
				)
			} else {
				slog.Warn("failed to create task claim work log",
					"task_id", taskID,
					"agent_id", actor.AgentID,
					"error", err,
				)
			}
		}
	}

	return &ClaimResult{
		Task:           updated,
		PreviousStatus: prevStatus,
		ClaimedAt:      now,
		Authorship:     authorship,
	}, nil
}

// Complete performs the shared complete-task pipeline:
//
//  1. Validate args (task_id, agent_id, summary all required).
//  2. GetTask. If missing -> ErrNotFound.
//  3. Classify the source through optional CompletionEntryPolicy, otherwise
//     retain claimed/in_progress entry. An authorized terminal retry returns
//     before any write or effect through CompletionRetryAuthorizer.
//  4. Reject an ineligible live source, then authorize ownership/lock policy.
//  5. Run optional provenance policy and resolve a nonempty process-owned target.
//  6. Require the audited lifecycle capability (no post-write audit fallback).
//  7. Atomically write lifecycle + history with OCC and actor/summary.
//  8. IncrementCompleted (best-effort).
//  9. Record supplemental work; tolerate only capability absence, report errors.
//
// CRITICAL DESIGN NOTE: ownership is enforced in the Authorizer, NOT
// hard-coded in the handler. Cloud's CompleteTask body has no agent_id field,
// but we never call that method — we go through UpdateLifecycle which DOES
// take expected_updated_at. The Authorizer's ownership check + the OCC
// condition together make ownership enforcement race-safe even on
// eventually-consistent BigQuery: if a competing actor won the race between
// GetTask and UpdateLifecycle, the row's updated_at changed and
// UpdateLifecycle returns ErrConflict. We never silently let the wrong agent
// win, regardless of backend storage shape.
func (h *Handler) Complete(ctx context.Context, taskID, summary string, actor Actor, opts ...CompleteOption) (*CompleteResult, error) {
	if h.CompletionInputCheck != nil {
		if err := h.CompletionInputCheck(taskID, actor.AgentID, summary); err != nil {
			return nil, err
		}
	} else {
		if taskID == "" {
			return nil, fmt.Errorf("task_id is required: %w", ErrInvalid)
		}
		if actor.AgentID == "" {
			return nil, fmt.Errorf("agent_id is required: %w", ErrInvalid)
		}
		if strings.TrimSpace(summary) == "" {
			return nil, fmt.Errorf("summary is required: %w", ErrInvalid)
		}
	}

	current, err := h.Store.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, fmt.Errorf("task %s: %w", taskID, ErrNotFound)
	}

	// Status precondition first — matches weft-local
	// TaskService.Complete ordering so the
	// caller's error class is stable (todo -> ErrInvalid "cannot complete
	// from todo" BEFORE any owner/lock check). Reordering would surface
	// ErrForbidden for an unclaimed task in todo, which contradicts the
	// guidance string ("you don't own this" reads wrong when nobody does).
	entry := CompletionEntry{Allowed: current.Status == StatusClaimed || current.Status == StatusInProgress}
	if policy, ok := h.Process.(CompletionEntryPolicy); ok {
		entry, err = policy.CompletionEntry(ctx, current)
		if err != nil {
			return nil, err
		}
	}
	if entry.Terminal {
		if current.CompletedAt == nil {
			return nil, fmt.Errorf("completion retry lacks completed_at: %w", ErrInvalid)
		}
		auth, ok := h.Auth.(CompletionRetryAuthorizer)
		if !ok {
			return nil, fmt.Errorf("completion retry authorization unavailable: %w", ErrForbidden)
		}
		if err := auth.AuthorizeCompletionRetry(ctx, actor, current); err != nil {
			return nil, err
		}
		return &CompleteResult{Task: current, PreviousStatus: current.Status, CompletedAt: *current.CompletedAt, Summary: summary}, nil
	}
	if !entry.Allowed {
		return nil, h.completionStatusError(ctx, current, entry)
	}

	// Ownership + tenant + lock policy are entirely the Authorizer's job
	// — see the interfaces.go contract. Both cloud (strict owner) and
	// local (coordinator override + lock check) authorizers enforce
	// claimed_by here, closing the tasks-sb-2 divergence by construction.
	if err := h.Auth.AuthorizeTask(ctx, OpComplete, actor, current); err != nil {
		return nil, err
	}

	// Completion policy hook. Runs AFTER auth (so a stranger cannot probe the
	// policy by guessing task IDs) and BEFORE the lifecycle write (so refusal
	// leaves the task untouched).
	// nil collaborator = skip (preserves original behavior; cloud + any
	// non-migrated caller see no change). Bypass intent is read from the
	// explicit WithCompletionBypass option (sibling of
	// service.WithTransitionIntent). There is no context-key side channel.
	if h.Provenance != nil {
		bypass := resolveCompleteConfig(opts).bypass

		// Regression guard: an operator-stamped bypass MUST land in the
		// audit log unconditionally — even if the policy returns OK without
		// needing the bypass. The bypass intent is the auditable fact; whether
		// the policy needed to act on it is secondary.
		if bypass != (CompletionBypass{}) {
			slog.Info(
				"task completion received operator bypass intent",
				"task_id", taskID,
				"agent_id", actor.AgentID,
				"bypass_force", bypass.Force,
				"bypass_operator", bypass.Operator,
				"bypass_reason", bypass.Reason,
			)
		}

		res, provErr := h.Provenance.CheckTaskProvenance(ctx, current, bypass.Force)
		if provErr != nil {
			return nil, fmt.Errorf("task %s: provenance policy error: %w", taskID, provErr)
		}
		if !res.OK {
			return nil, fmt.Errorf(
				"task %s: completion blocked by policy: %s: %w",
				taskID, res.Reason, ErrInvalid,
			)
		}
	}

	target, err := h.Process.CompletionTarget(ctx, current)
	if err != nil {
		return nil, err
	}
	if target == "" {
		return nil, fmt.Errorf("completion resolver returned an empty target: %w", ErrInvalid)
	}

	// Completion does not run the claim-time transition gate. Each plugin owns
	// its completion target through Process and its evidence checks through
	// Provenance. The local service supplies a process-aware completion
	// policy while retaining its claim-time prerequisites.

	prevStatus := current.Status
	now := h.Now()
	completedAtPtr := &now
	completed := target
	empty := ""
	patch := LifecyclePatch{
		Status:            &completed,
		ClaimedBy:         &empty,                           // clear
		AssignedTo:        &empty,                           // clear
		ClaimedAt:         TimePatch{Set: true, Value: nil}, // clear (NULL)
		CompletedAt:       TimePatch{Set: true, Value: completedAtPtr},
		ExpectedUpdatedAt: &current.UpdatedAt,
	}
	updated, err := h.updateWithHistoryFrom(ctx, current, taskID, patch, actor.AgentID, summary)
	if err != nil {
		return nil, err
	}

	if h.Agents != nil {
		_ = h.Agents.IncrementCompleted(ctx, actor.AgentID)
	}
	if err := h.recordLifecycleWork(ctx, taskID, actor.AgentID, "complete", summary); err != nil {
		return nil, err
	}

	return &CompleteResult{
		Task:           updated,
		PreviousStatus: prevStatus,
		CompletedAt:    now,
		Summary:        summary,
	}, nil
}

// ResolveEscalationResult is the structured payload returned by
// ResolveEscalation. Resolution is the post-resolve escalation row
// (status=resolved with the answer + resolved_by timestamps populated).
// Task is the post-reopen task row when the escalation carried a TaskID
// AND the reopen succeeded; nil otherwise (the caller can render a
// degraded-mode guidance hint when this is nil).
// ReopenError captures the underlying reopen failure (if any) so the
// caller can surface a structured guidance hint instead of swallowing
// the error silently.
type ResolveEscalationResult struct {
	Resolution  *Resolution
	Task        *Task
	ResolvedAt  time.Time
	ReopenError error
}

// ResolveEscalation performs the shared resolve-escalation pipeline:
//
//  1. Validate args (id, answer required) + Escalations dependency.
//  2. GetEscalation. If missing -> ErrNotFound.
//  3. ResolveEscalation against the sink (sets status=resolved + answer +
//     resolved_at + resolved_by).
//  4. Publish ResolutionEvent (best-effort; nil publisher is a no-op).
//  5. If the resolved escalation references a TaskID, force-transition
//     the task back to StatusInProgress with the actor as the claimant
//     (re-establishing ownership per the in_progress invariant).
//     Reopen errors are returned in ReopenError, NOT promoted to a
//     handler error — the escalation IS resolved at that point.
//  6. Record supplemental work; report genuine errors in ReopenError. An
//     unsupported event is allowed because the status row is already durable.
//
// CRITICAL: the reopen step writes lifecycle directly (force-transition)
// rather than going through Process.ValidateTransition. This mirrors
// weft-local's escalation-resolve path, which force-transitions
// (TaskTransitionCommand.Force): an escalation can be resolved from
// any task status (claimed/in_progress/blocked); the force bypass is
// required for the worker resume contract.
func (h *Handler) ResolveEscalation(ctx context.Context, id, answer string, actor Actor) (*ResolveEscalationResult, error) {
	if id == "" {
		return nil, fmt.Errorf("id is required: %w", ErrInvalid)
	}
	if answer == "" {
		return nil, fmt.Errorf("answer is required: %w", ErrInvalid)
	}
	if h.Escalations == nil {
		return nil, fmt.Errorf("resolve_escalation requires Escalations sink: %w", ErrInvalid)
	}

	// Look up first so a missing/wrong id fails BEFORE we mutate state.
	// The adapter is expected to return ErrNotFound for missing rows.
	existing, err := h.Escalations.GetEscalation(ctx, id)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, fmt.Errorf("escalation %s: %w", id, ErrNotFound)
	}

	resolvedBy := actor.AgentID
	if resolvedBy == "" {
		// Mirror weft-local's escalationResolvedBy fallback (session id /
		// "operator"). The handler does not know about MCP sessions, so it
		// just records a generic marker when actor is unset — adapters that
		// want richer attribution should populate Actor.AgentID at the
		// dispatch layer.
		resolvedBy = "operator"
	}

	resolution, err := h.Escalations.ResolveEscalation(ctx, id, answer, resolvedBy)
	if err != nil {
		return nil, err
	}
	if resolution == nil {
		return nil, fmt.Errorf("resolve_escalation %s: adapter returned nil resolution", id)
	}

	now := h.Now()
	result := &ResolveEscalationResult{
		Resolution: resolution,
		ResolvedAt: now,
	}

	publish := func() {
		// Best-effort publish. nil publisher is a no-op (cloud may run without
		// a publisher wired today; the future Pub/Sub publisher slot is open).
		if h.Publisher != nil {
			msg := ResolutionEvent{
				TaskID:       resolution.TaskID,
				EscalationID: resolution.ID,
				Answer:       resolution.Answer,
				Question:     resolution.Question,
				Metadata:     resolution.Metadata,
			}
			if pubErr := h.Publisher.PublishResolution(ctx, msg); pubErr != nil {
				// Publish failure is logged + ignored after the guarded reopen
				// committed. Adapters that need strict publish-or-rollback semantics
				// can enforce that in their wrapper.
				slog.Error("failed to publish escalation resolution",
					"escalation_id", resolution.ID,
					"task_id", resolution.TaskID,
					"error", pubErr,
				)
			}
		}
	}

	// Reopen the task to in_progress (with claimant) after entry policy so the
	// worker resumes. Skip when there's no TaskID (rare, but the local
	// handler guards on this and we mirror that).
	if resolution.TaskID == "" {
		publish()
		return result, nil
	}

	current, err := h.Store.GetTask(ctx, resolution.TaskID)
	if err != nil {
		// Mirror weft-local at line 104-109: surface the reopen failure
		// without rolling back the resolve. The escalation IS resolved.
		result.ReopenError = err
		return result, nil
	}
	if current == nil {
		result.ReopenError = fmt.Errorf("task %s: %w", resolution.TaskID, ErrNotFound)
		return result, nil
	}

	inProgress := StatusInProgress
	patch := LifecyclePatch{
		Status:            &inProgress,
		ClaimedBy:         &resolvedBy,
		AssignedTo:        &resolvedBy,
		ClaimedAt:         TimePatch{Set: true, Value: &now},
		CompletedAt:       TimePatch{Set: true}, // reopening clears completion
		ExpectedUpdatedAt: &current.UpdatedAt,
	}
	// The escalation was already resolved in its own store. Only this task
	// reopen and its history are atomic; failure remains an explicit ReopenError.
	updated, err := h.updateWithHistoryFrom(ctx, current, resolution.TaskID, patch, resolvedBy, "escalation resolved")
	if err != nil {
		result.ReopenError = err
		return result, nil
	}
	result.Task = updated
	publish()

	if err := h.recordLifecycleWork(ctx, resolution.TaskID, resolvedBy, "escalation_resolved", answer); err != nil {
		result.ReopenError = err
	}

	return result, nil
}

// DefaultProcessResolver implements the SDLC default lifecycle semantics: a
// fixed claimable set (todo, ready_for_implementation, needs_design),
// completion target = StatusCompleted, and a no-op transition validator
// (callers needing strict per-process transitions should provide their own).
//
// Cloud uses this default. Local installs a process-aware resolver that
// delegates to internal/process.StateMachine + design enforcement.
type DefaultProcessResolver struct{}

// ValidateTransition accepts any transition (cloud delegates state-machine
// gating to the data-service /lifecycle endpoint).
func (DefaultProcessResolver) ValidateTransition(_ context.Context, _ *Task, _ Status) error {
	return nil
}

// IsClaimable returns true when current.Status is one of the static SDLC
// claimable states. Mirrors weft-local's legacy claimableStatuses map.
func (DefaultProcessResolver) IsClaimable(_ context.Context, current *Task) (bool, error) {
	switch current.Status {
	case StatusTodo, StatusReadyForImplementation, StatusNeedsDesign:
		return true, nil
	default:
		return false, nil
	}
}

// CompletionTarget always returns StatusCompleted under the default process.
func (DefaultProcessResolver) CompletionTarget(_ context.Context, _ *Task) (Status, error) {
	return StatusCompleted, nil
}

// StrictOwnerAuthorizer is the default Authorizer for cloud: it enforces
// claimed_by == actor.AgentID on complete (closes tasks-sb-2 by
// construction) and otherwise allows. Cloud wraps this in a tenant-scope
// authorizer if tenant policy is needed.
type StrictOwnerAuthorizer struct{}

// AuthorizeTask enforces ownership on complete operations. Claim has no
// ownership precondition (the task may be unowned). Returns wrapped
// ErrForbidden on rejection.
func (StrictOwnerAuthorizer) AuthorizeTask(_ context.Context, op Operation, actor Actor, task *Task) error {
	if op != OpComplete {
		return nil
	}
	if task.ClaimedBy != actor.AgentID {
		if IsStaleEmptyClaim(task) {
			return StaleEmptyClaimError(task.ID, task.Status, ErrForbidden)
		}
		return fmt.Errorf(
			"task %s is claimed by %q, not %q: %w",
			task.ID, task.ClaimedBy, actor.AgentID, ErrForbidden,
		)
	}
	return nil
}
