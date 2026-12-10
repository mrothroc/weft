package dispatch

import (
	"context"
	"log/slog"
	"time"

	coreknowledge "wefthq.dev/weft/core/knowledge"
	"wefthq.dev/weft/internal/executor"
)

// --- Work sessions ----------------------------------------------------------

// Neutral work-session terminal status strings. The daemon stamps these onto
// sessions it opens; the plugin's storage maps them to its own status type.
const (
	WorkSessionStatusEnded     = "ended"
	WorkSessionStatusAbandoned = "abandoned"
)

// WorkSessionBegin describes a request to open a persistent work-session row.
// All fields are plain identifiers/paths — no SDLC entity is referenced.
type WorkSessionBegin struct {
	AgentID         string
	TaskID          string
	RepoRoot        string
	ExecutionSource string
	ReleaseID       string
	Metadata        map[string]string
}

// WorkSessionRecord carries a session ID and the provider's begin provenance.
// Only an explicit false Resumed establishes that this begin created the
// session. Unknown (nil) has the same cleanup protection as resumed (true).
type WorkSessionRecord struct {
	ID      string
	Resumed *bool
}

// WorkSessionBeginner exposes ordinary persistent work-session operations.
// Implementations in plugin-aware composition packages (e.g.
// internal/pluginruntime) wrap the active plugin's session store.
//
// nil = no session attachment. The BeginSessionIfAvailable/EndSessionIfAvailable
// helpers are nil-safe so callers that have not wired a beginner retain the
// pre-session behavior unchanged.
type WorkSessionBeginner interface {
	BeginWorkSession(ctx context.Context, p WorkSessionBegin) (*WorkSessionRecord, error)
	EndWorkSession(ctx context.Context, id string, status string) error
}

// --- Dispatch prerequisites (primers) ---------------------------------------

// PrimerRef is a neutral required-primer reference. Type and State are opaque
// strings the daemon never interprets — it only renders them. A plugin defines
// what kinds (e.g. "design") and states it requires.
type PrimerRef struct {
	Type  string
	State string
}

// PrerequisiteResult is the neutral outcome of a dispatch-time prerequisite
// check. MayBegin=false blocks dispatch; Reason + RequiredPrimers drive the
// operator-facing message.
type PrerequisiteResult struct {
	MayBegin        bool
	Reason          string
	RequiredPrimers []PrimerRef
}

// PrerequisitePolicyFunc is the callable the daemon consumes to decide whether
// a task may be dispatched. It receives the neutral DispatchTask and returns a
// neutral result. nil = no dispatch blocking.
type PrerequisitePolicyFunc func(ctx context.Context, task DispatchTask, force bool) (PrerequisiteResult, error)

// --- Task lifecycle ---------------------------------------------------------

// DispatchTask is the minimal neutral view of a task the daemon dispatch paths
// read. The plugin maps its canonical task entity to this shape.
type DispatchTask struct {
	ID        string
	Title     string
	Status    string
	ProjectID string
	ReleaseID string
}

// DispatchLifecycle is the neutral task-lifecycle collaborator the daemon uses
// instead of importing the plugin's task service. It exposes exactly the
// operations the dispatch paths need; the concrete implementation (which holds
// the plugin task service and owns status constants + transition options) lives
// in a plugin-aware composition package.
type DispatchLifecycle interface {
	// Get returns the neutral view of a task, or (nil, nil) when not found.
	Get(ctx context.Context, taskID string) (*DispatchTask, error)
	// ProjectProcessNameForTask resolves the workflow process name for a task.
	ProjectProcessNameForTask(ctx context.Context, taskID string) (string, error)
	// ReopenForRedispatch transitions a task back to its in-progress state and
	// (re-)establishes ownership under claimant, forcing the transition. The
	// plugin owns the actual status constant and transition options.
	ReopenForRedispatch(ctx context.Context, taskID, reason, claimant string) error
	// RestoreEscalated rolls a task back to its escalated state and clears the
	// claim established by ReopenForRedispatch, forcing the transition.
	RestoreEscalated(ctx context.Context, taskID, reason string) error
	// EscalatedState returns the opaque status value that marks a task as
	// escalated (redispatch precondition). The daemon compares it against a
	// task's Status without interpreting the value, so core hardcodes no SDLC
	// status constant.
	EscalatedState() string
}

// --- nil-safe session helpers ----------------------------------------------

// dispatchCleanupGrace bounds every detached dispatch-cleanup operation (work-
// session end, redispatch rollback). It is a small, named, non-configurable
// budget on purpose: cleanup is bookkeeping, not work, and a wedged store must
// not be able to pin the dispatch handler indefinitely.
const dispatchCleanupGraceDefault = 5 * time.Second

// dispatchCleanupGrace is the effective budget. It is a variable so tests can
// shrink their own wait; production only ever reads dispatchCleanupGraceDefault.
var dispatchCleanupGrace = dispatchCleanupGraceDefault

type schedulerRecoveryDeadlineKey struct{}

// DetachedCleanupContext returns a context for dispatch CLEANUP that survives
// the cancellation of the request that triggered it, bounded by
// dispatchCleanupGrace.
//
// The request context is often ALREADY cancelled when cleanup runs — that is
// frequently WHY we are cleaning up (a submit failed BECAUSE the request was
// cancelled or timed out). Running the rollback / session-end on that dead ctx
// made the cleanup silently no-op, leaving a task stuck in_progress under the
// redispatch sentinel and a work-session row active forever. WithoutCancel
// removes only cancellation: request identity and routing values are still
// carried, so plugin calls keep the same provenance. The timeout keeps the
// cleanup bounded so a wedged store cannot pin the handler. A cleanup that
// still fails (timeout or store error) is logged by the caller, so the
// stranded state is visible rather than silent. Same shape as the
// worker bridge's detached terminal commit (detachedTerminalContext in
// plugins/weft-local/pluginserver) and core/worker's cleanupCheckpoint.
func DetachedCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return detachedCleanupContext(ctx, context.WithDeadline)
}

func detachedCleanupContext(ctx context.Context, factory func(context.Context, time.Time) (context.Context, context.CancelFunc)) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(dispatchCleanupGrace)
	// A reconciliation pass owns one total budget, including detached cleanup.
	// Preserve that ceiling even when removing caller cancellation below.
	if recovery, ok := ctx.Value(schedulerRecoveryDeadlineKey{}).(time.Time); ok && recovery.Before(deadline) {
		deadline = recovery
	}
	return schedulerCleanupContext(ctx, deadline, factory)
}

// BeginSessionIfAvailable opens a persistent work session when a beginner is
// configured. Returns (nil, nil) when no beginner is wired — callers MUST
// treat the nil session as "no session attached". Returns (nil, err) when a
// beginner IS wired but storage errored.
func BeginSessionIfAvailable(ctx context.Context, b WorkSessionBeginner, p WorkSessionBegin) (*WorkSessionRecord, error) {
	if b == nil {
		return nil, nil
	}
	sess, err := b.BeginWorkSession(ctx, p)
	if err != nil {
		return nil, err
	}
	return sess, nil
}

// EndSessionIfAvailable closes a previously-opened work session. Empty
// sessionID is a no-op. The close runs on a DETACHED, bounded context
// (DetachedCleanupContext): the caller is frequently ending the session
// precisely because its request failed or was cancelled, and a close on a dead
// ctx would silently leave the row active. Errors remain non-fatal — an
// end-time bookkeeping failure must not mask the work outcome — but are logged
// with the session id and status so an orphaned row is visible rather than
// silent.
func EndSessionIfAvailable(ctx context.Context, b WorkSessionBeginner, sessionID string, status string) {
	if b == nil || sessionID == "" {
		return
	}
	cleanupCtx, cancel := DetachedCleanupContext(ctx)
	defer cancel()
	if err := b.EndWorkSession(cleanupCtx, sessionID, status); err != nil {
		slog.Warn("failed to end work session",
			"session_id", sessionID,
			"status", status,
			"error", err,
		)
	}
}

// TaskCreator creates tasks in the task lifecycle store. Used by adhoc
// enqueue to create a task (and get a valid ID) before submitting to the
// dispatch queue. Task ID generation is owned by the task-lifecycle store,
// not the dispatch queue.
type TaskCreator interface {
	CreateTask(ctx context.Context, projectID, title, description, priority string) (taskID string, err error)
}

// DispatchDeps holds the neutral hydration dependencies shared by dispatch paths.
type DispatchDeps struct {
	Lifecycle       DispatchLifecycle
	Hydrator        executor.Hydrator
	KnowledgeSearch coreknowledge.SearchFunc
}
