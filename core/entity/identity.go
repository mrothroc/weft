package entity

import "time"

// Kind names a plugin-owned entity type. Plugins declare the kinds they
// support in their manifest; the host never compares Kind values against
// a fixed allowlist. The bare string form keeps the host neutral and lets
// plugins introduce new kinds without a core-side change.
//
// Convention: lowercase, ASCII letters/digits/hyphens. Plugins SHOULD use
// the same identifier they use for the entity's wire JSON tag root.
type Kind string

// Ref uniquely identifies an instance of a Kind. Ref is the only entity
// handle the host passes around; it carries no payload.
//
// Equality semantics: two Refs are equal iff both Kind and ID are equal.
// Empty Kind or empty ID is invalid; providers MUST return
// ErrInvalid when handed a zero-value Ref.
type Ref struct {
	Kind Kind   `json:"kind"`
	ID   string `json:"id"`
}

// IsZero reports whether r is the zero-value Ref. Callers that accept a
// Ref from external input use IsZero before dispatching to a Provider.
func (r Ref) IsZero() bool { return r.Kind == "" && r.ID == "" }

// Record is the canonical read shape returned by Provider.Get, List, and
// the mutation methods that yield a post-state record.
//
// The header fields (Ref, Lifecycle, Version, CreatedAt, UpdatedAt) are
// the only metadata the host inspects directly. Data carries the
// plugin-defined payload as opaque key/value pairs; the host stores and
// forwards Data verbatim and never decodes individual keys.
//
// Lifecycle is the current stage when the kind supports a state machine.
// Zero value ("") means "this kind has no lifecycle" and is fully valid.
//
// Version is the OCC token associated with the current state of the
// record. Callers may echo it back into UpdateOp.IfMatchVersion or
// LifecycleOp.IfMatchVersion to guard against concurrent modifications.
// The token is opaque; do not parse.
type Record struct {
	Ref       Ref            `json:"ref"`
	Data      map[string]any `json:"data"`
	Lifecycle LifecycleStage `json:"lifecycle,omitempty"`
	Version   string         `json:"version,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
}
