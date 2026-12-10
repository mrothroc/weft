package tasks

import (
	"errors"
	"time"
)

// Status is the neutral task status enum used by the shared handler. It is
// the union of states that BOTH weft-local and cloud accept on the lifecycle
// boundary; per-project process resolvers may extend the set via
// ProcessResolver.ValidateTransition without changing this type.
type Status string

const (
	StatusTodo                   Status = "todo"
	StatusNeedsDesign            Status = "needs_design"
	StatusReadyForImplementation Status = "ready_for_implementation"
	StatusClaimed                Status = "claimed"
	StatusInProgress             Status = "in_progress"
	StatusCompleted              Status = "completed"
	StatusBlocked                Status = "blocked"
	StatusCancelled              Status = "cancelled"
)

// Operation names the high-level lifecycle action being performed. Used by
// Authorizer.AuthorizeTask so a single Authorizer can express different rules
// per operation (e.g. allow listing but not deleting).
type Operation string

const (
	OpClaim    Operation = "claim"
	OpComplete Operation = "complete"
)

// Actor identifies who is invoking an operation. Local mode populates only
// AgentID and leaves TenantID empty. Cloud mode populates both from the
// inbound request context (the cloud Authorizer enforces tenant scoping).
type Actor struct {
	AgentID  string
	TenantID string
}

// Task is the shared handler's neutral task view. Adapters translate from
// their native row/domain types into this struct on read and into
// LifecyclePatch on write. The fields are the subset the handler reasons
// about — body text fields (title/description/AC) are passed through opaquely
// in metadata-carrying structs (not in the initial implementation).
//
// LockedBy carries the worker-runtime completion lock. When non-empty, only
// the matching caller (or the lock holder via Authorizer.AuthorizeTask) may
// complete the task. Cloud has no lock concept today; adapters leave LockedBy
// empty in that case.
type Task struct {
	ID          string
	Title       string
	ProjectID   string
	ReleaseID   string
	Status      Status
	ClaimedBy   string
	AssignedTo  string
	LockedBy    string
	ClaimedAt   *time.Time
	CompletedAt *time.Time
	UpdatedAt   time.Time
}

// TimePatch encodes the tri-state semantics of an optional time field on a
// lifecycle update:
//
//	{Set: false}                          -> do not change
//	{Set: true,  Value: nil}              -> clear (write NULL)
//	{Set: true,  Value: &t}               -> set to t
//
// This matches weft-local's **time.Time convention (nil = no change,
// *(nil) = clear, *(t) = set) and cloud's UpdateTaskLifecycleParams
// tri-state contract documented at pkg/storage/params.go.
type TimePatch struct {
	Set   bool
	Value *time.Time
}

// LifecyclePatch is the neutral envelope for a conditional lifecycle write.
// It mirrors the union of weft-local's TaskLifecycleUpdate and cloud's
// UpdateTaskLifecycleParams, so an adapter can translate either way without
// loss. ExpectedUpdatedAt provides optimistic concurrency control: when
// non-nil, the store MUST condition the UPDATE on the row's current
// updated_at matching and return ErrConflict otherwise.
type LifecyclePatch struct {
	Status             *Status
	ClaimedBy          *string // nil = no change, "" = clear, value = set
	AssignedTo         *string
	ClaimedAt          TimePatch
	CompletedAt        TimePatch
	ExpectedUpdatedAt  *time.Time // OCC; nil disables the check
	WriteStatusHistory bool
	ChangedBy          string
	ChangeReason       *string // nil and an explicitly empty reason remain distinct
	// StatusHistoryRecorded is an optional invocation-local OUTPUT receipt.
	// Only a committed history write may set it true; it is not wire input.
	StatusHistoryRecorded *bool
}

// Resolution is the shared handler's neutral view of an escalation row.
// Adapters translate from the backend's native escalation type into this
// struct on read and on write. The handler relies on TaskID, Question,
// and Metadata to drive the post-resolve task reopen + publish path.
//
// Status carries the escalation lifecycle state ("pending", "resolved",
// etc.); the shared handler reads it on GetEscalation to gate idempotency
// (an already-resolved escalation MAY return ErrConflict at the adapter
// boundary, but the handler does not impose that policy). ResolvedAt is
// non-nil only on resolved rows.
type Resolution struct {
	ID         string
	TaskID     string
	Status     string
	Question   string
	Answer     string
	ResolvedBy string
	ResolvedAt *time.Time
	Metadata   map[string]string
}

// ResolutionEvent is the publish-side payload describing a just-resolved
// escalation. Carries the minimum the cloud job-launcher needs to resume
// the paused task (image digest + workspace URI are looked up from
// Firestore by TaskID; cf. internal/daemon/escalation.ResolutionMessage).
// Metadata is opaque pass-through populated from the originating
// Resolution.Metadata.
type ResolutionEvent struct {
	TaskID       string
	EscalationID string
	Answer       string
	Question     string
	Metadata     map[string]string
}

// Shared sentinel errors. Adapters MUST wrap their native errors to one of
// these so the shared handler can render consistent guidance regardless of
// backend. Mapping rules (storage-error -> shared-error) live in each
// adapter, NOT in this package.
var (
	ErrNotFound  = errors.New("task not found")
	ErrInvalid   = errors.New("invalid argument")
	ErrConflict  = errors.New("conflict")
	ErrForbidden = errors.New("forbidden")
)
