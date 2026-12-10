package designs

import (
	"errors"
	"time"

	"wefthq.dev/weft/sdlc-contract/toolvocab"
)

// Design is the shared handler's neutral design view. Adapters translate
// from their native row/domain types (internal/model.Design on local,
// storage.DesignDocumentResult on cloud) into this struct on read and
// from CreateParams into the backend's native call on write. The fields
// are the subset the handler reasons about: identity + lifecycle status
// + the canonical 6-section content envelope. Per-mode metadata
// (TaskTitle, ApprovalStatus, etc.) is opaque to the shared handler and
// recomposed in the adapter return path when callers need it.
type Design struct {
	ID        string
	TaskID    string
	Status    string
	Content   string // XML-tagged canonical envelope (local-shape)
	Author    string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// CreateParams is the neutral envelope for a design-create call. The
// handler assembles supplied Sections into the canonical XML-tagged
// envelope via the configured FramingStripper before calling
// DesignStore.CreateDesign.
//
// TaskID is required; the handler refuses an empty value with ErrInvalid
// up front. Author carries the identity resolved by the ordinary caller and
// may be empty only when replaying history that predates authorship recording.
// Sections is a map keyed by section name (one of
// CanonicalSections()); create requires at least one non-empty section
// after framing strip. Required-section completeness is enforced by the
// design review gate.
type CreateParams struct {
	TaskID   string
	Author   string
	Sections map[string]string
}

// StoreCreateParams is the already-assembled persistence request passed from
// the shared handler to a backend adapter. Keeping these fields in a struct
// makes future identity metadata explicit instead of extending a positional
// string signature again.
type StoreCreateParams struct {
	TaskID           string
	Author           string
	AssembledContent string
}

// CreateResult is the structured payload returned by Create. Design is
// the post-write row (with ID + UpdatedAt populated by the adapter).
// Assembled is the canonical XML-tagged content the handler validated +
// passed to the store; callers MAY surface it for display but it is
// identical to what the store persisted.
type CreateResult struct {
	Design    *Design
	Assembled string
}

// CanonicalSections returns a copy of the authoring order used for assembly.
func CanonicalSections() []string {
	return toolvocab.DesignSections()
}

// RequiredSections returns the sections checked by design review.
func RequiredSections() []string {
	return CanonicalSections()
}

// FramingResult is the outcome of a single FramingStripper.Strip call.
// Cleaned is the post-strip text (may equal Input when nothing was
// stripped); Stripped indicates whether anything was removed; Trigger
// names the framing pattern matched (best-effort, for logging only —
// the handler does not branch on this). Adapters use the boolean to
// emit structured-log warnings the same way weft-local does today.
type FramingResult struct {
	Cleaned  string
	Stripped bool
	Trigger  string
}

// Shared sentinel errors. Adapters MUST wrap their native errors to one
// of these so the shared handler can render consistent guidance
// regardless of backend. Mapping rules (storage-error -> shared-error)
// live in each adapter, NOT in this package.
var (
	ErrNotFound  = errors.New("design not found")
	ErrInvalid   = errors.New("invalid argument")
	ErrConflict  = errors.New("conflict")
	ErrForbidden = errors.New("forbidden")
)
