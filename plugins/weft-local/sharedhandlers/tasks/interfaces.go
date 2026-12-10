package tasks

import (
	"context"
	"errors"
)

// ErrCapabilityUnavailable is how an AuditSink declares that a capability is
// ABSENT BY DESIGN rather than broken. A sink returns it (directly or wrapped,
// so the sink keeps its own descriptive message) when the backend has no
// persistence surface for the record at all — as opposed to having one that
// failed.
//
// The distinction exists because the handler's failure logging is the operator's
// dropped-audit alarm, and an alarm that fires on every single invocation is one
// nobody reads. Cloud has no task work-log surface, so every cloud claim made
// RecordWork return an error and the handler warn about it; the warning carried
// no information and cost the attention a genuine dropped write would need.
//
// This is NOT a licence to report success for a write that never happened — the
// sink still returns an error and the handler still treats the record as not
// written. Only the LOG LEVEL and the message change: an unavailable capability
// is logged at Debug and says so, while any other error keeps its Warn. A reader
// can therefore tell "absent by design" from "broken" without reading the sink's
// source. Sinks that own the fact are expected to state it once themselves
// (cloud's does, via sync.Once).
//
// Callers with a hard audit requirement must NOT treat this as benign: a WAIVED
// claim still fails hard when the sink is unavailable, because its status row is
// the handoff's only record.
var ErrCapabilityUnavailable = errors.New("audit capability unavailable")

// TaskStore is the minimal persistence surface the shared handler depends on.
// Two methods only — read by id, conditional lifecycle write — to keep
// adapters small and the OSS surface stable.
//
// Cloud (BFFStore.UpdateTaskLifecycle exists at pkg/storage/bff/store.go:162)
// and local (lifecycleStore.UpdateTaskLifecycle at internal/storage/store.go:156)
// each already implement these two operations natively; the adapters are
// pure type translation.
type TaskStore interface {
	GetTask(ctx context.Context, id string) (*Task, error)
	UpdateLifecycle(ctx context.Context, id string, patch LifecyclePatch) (*Task, error)
}

// AuditedTaskStore opts into the completion/reopen persistence contract. A
// requested history row and the lifecycle update MUST commit together or leave
// both unchanged. Unsupported backends must refuse BEFORE mutation; checking
// a second write's error after the task commits does not satisfy this contract.
// An explicit method prevents older adapters from silently ignoring new patch
// fields. SQLite uses a transaction; cloud's authoritative Firestore writer
// already has one. The legacy BigQuery lifecycle adapter only updates the task
// and ignores audit fields: it must not opt in by delegating to that method.
// Downstream cloud adoption must migrate its adapter before updating its pin.
type AuditedTaskStore interface {
	TaskStore
	UpdateLifecycleWithAudit(ctx context.Context, id string, patch LifecyclePatch) (*Task, error)
}

// Authorizer answers "may this actor perform op on task?". This is the sole
// place ownership / lock / tenant policy is enforced for lifecycle operations.
// Different deployments wire different policies:
//
//   - Cloud's authorizer enforces strict tenant scoping + strict
//     claimed_by == actor.AgentID for complete (enforced by
//     construction).
//   - Local's authorizer enforces claimed_by == actor.AgentID OR coordinator
//     override (canOverrideClaimOwner) and rejects complete when LockedBy is
//     held by a different worker runtime (checkCompletionLock).
//
// Ownership is intentionally NOT hard-coded in the handler so callers can
// express coordinator-override and lock-authority policy without forking the
// pipeline. Implementations MUST wrap ErrForbidden when rejecting so the
// handler can render consistent guidance.
type Authorizer interface {
	AuthorizeTask(ctx context.Context, op Operation, actor Actor, task *Task) error
}

// ProcessResolver answers process-shape questions about a task's lifecycle:
// what target status to write on complete, whether a state is claimable, and
// whether a candidate transition is permitted.
//
// Local resolves per-project process definitions (.weft/process.yaml) so a
// non-SDLC project can claim from its initial state and complete to a custom
// terminal state. Cloud's resolver is currently static (SDLC) — per-project
// process in cloud is tracked separately.
//
// All three methods are required. Return ErrInvalid (or wrap it) to block.
// CompletionTarget MUST return a non-empty status; the handler uses it as
// the target of the complete-time UpdateLifecycle write.
type ProcessResolver interface {
	// ValidateTransition checks whether current.Status -> to is permitted by
	// the resolved process. Returns nil = permitted; ErrInvalid = blocked.
	ValidateTransition(ctx context.Context, current *Task, to Status) error

	// IsClaimable returns true when the task's current status is a claimable
	// state under the resolved process. Implementations may also enforce
	// per-process gating (e.g., design enforcement in local) by returning
	// false. When false, the handler rejects with a process-aware error.
	IsClaimable(ctx context.Context, current *Task) (bool, error)

	// CompletionTarget returns the status the handler should write when
	// completing. Defaults to StatusCompleted in most processes; non-SDLC
	// processes may resolve to a different terminal state.
	CompletionTarget(ctx context.Context, current *Task) (Status, error)
}

// AuditSink records status-transition and work-log entries. Calls are
// best-effort for ordinary claims: the shared handler logs failures but does
// NOT roll back the primary lifecycle write. A WAIVED claim is the narrow
// exception: its status row is the handoff's audit record, so a missing sink
// refuses before mutation and a failed post-write RecordStatus becomes a hard
// partial-application error. This otherwise matches weft-local's behavior at
// ordinary claim behavior. Completion and escalation reopen instead require
// AuditedTaskStore for their status history. Work logs are supplemental: cloud
// has no work-log surface, but its atomic status history persists the summary.
//
// A sink whose backend has no persistence surface for a given record MUST
// return an error wrapping ErrCapabilityUnavailable rather than nil: nil would
// report success for a write that never occurred, and a bare error would raise
// the operator's dropped-audit alarm for a permanent, intended condition.
type AuditSink interface {
	RecordStatus(ctx context.Context, taskID string, from Status, to Status, by string, reason string) error
	RecordWork(ctx context.Context, taskID string, agentID string, event string, summary string) error
}

// AgentSink ensures the agent row exists (claim path) and bumps the completed
// counter (complete path). Calls are best-effort by default;
// Handler.RequireAgentRegistration upgrades claim-time EnsureAgent failure to
// a hard error for deployments, such as weft-local, whose existing contract
// requires registration before the lifecycle write.
type AgentSink interface {
	EnsureAgent(ctx context.Context, agentID string) error
	IncrementCompleted(ctx context.Context, agentID string) error
}

// EscalationSink is the persistence surface the shared resolve_escalation
// handler depends on. Implementations translate the neutral Resolution
// envelope into the backend's native escalation row update + lookup. Both
// methods MUST be transactional from the caller's perspective: if
// ResolveEscalation returns success, the escalation row is durably
// updated to status=resolved.
//
// Local (sqlite escalation.Store) and cloud (BFFStore via the
// UpdateEscalationStatus storage method) each already implement this
// surface natively; the adapters are pure type translation.
type EscalationSink interface {
	// GetEscalation returns the escalation row identified by id. The
	// returned Resolution carries the task linkage and prior question/
	// metadata needed to drive task resume. Returns ErrNotFound when
	// the id does not exist.
	GetEscalation(ctx context.Context, id string) (*Resolution, error)

	// ResolveEscalation persists status=resolved + the supplied answer +
	// resolved_by + resolved_at, returning the post-update row. Both
	// the handler's PublishResolution side effect and the post-resolve
	// task reopen rely on the returned Resolution carrying the resolved
	// TaskID, Question, Metadata fields populated.
	ResolveEscalation(ctx context.Context, id, answer, resolvedBy string) (*Resolution, error)
}

// ResolutionPublisher publishes escalation resolution events so external
// workers (e.g. cloud job launcher) can resume a paused task. The
// publish call is best-effort: the shared handler logs publish failures
// but does NOT roll back the underlying escalation row update or the
// task reopen. Pass nil when no publisher is configured (the handler treats
// nil as a no-op).
type ResolutionPublisher interface {
	PublishResolution(ctx context.Context, msg ResolutionEvent) error
}

// ImplementationEntryPolicy validates actual entry into implementation. Providers
// include their design-state refusal before reporting unfinished dependencies.
// It is required only when a lifecycle write changes status to in_progress.
type ImplementationEntryPolicy interface {
	CheckImplementationEntry(context.Context, *Task) error
}

// ImplementationEntryCheck adapts a provider's policy closure.
type ImplementationEntryCheck func(context.Context, *Task) error

func (f ImplementationEntryCheck) CheckImplementationEntry(ctx context.Context, task *Task) error {
	return f(ctx, task)
}
