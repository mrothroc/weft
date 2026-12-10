package entity

// CreateOp expresses an intent to create a new entity of Kind. Data
// carries the plugin-defined creation payload. The plugin owns
// validation: missing required fields, unknown fields, and type mismatches
// MUST be reported via ErrInvalid.
type CreateOp struct {
	Kind Kind           `json:"kind"`
	Data map[string]any `json:"data"`
}

// UpdateOp expresses a partial update against the referenced entity.
//
// Field semantics:
//
//   - Fields present in Data are written.
//   - Fields absent from Data are unchanged.
//   - To clear a field explicitly, set the key to the typed zero value
//     (plugin-defined convention; the host does not interpret the value).
//     Plugins that need to distinguish "absent" from "present-with-zero"
//     SHOULD document the convention in their entity schema.
//
// IfMatchVersion enables end-to-end optimistic concurrency. When set, the
// storage layer compares it against the stored version token and returns
// ErrConflict on mismatch. Empty string means "no OCC check".
// The token is opaque; callers MUST NOT parse it.
type UpdateOp struct {
	Ref            Ref            `json:"ref"`
	Data           map[string]any `json:"data"`
	IfMatchVersion string         `json:"if_match_version,omitempty"`
}

// DeleteOp deletes a single entity by Ref.
//
// Providers MUST return ErrNotFound when the entity does not exist.
// Soft-delete vs hard-delete is a plugin-internal decision; the host never
// observes the distinction.
type DeleteOp struct {
	Ref Ref `json:"ref"`
}

// GetOp fetches a single entity by Ref. Providers return ErrNotFound when
// no such entity exists.
type GetOp struct {
	Ref Ref `json:"ref"`
}

// ListOp queries entities of a Kind with optional filtering and
// pagination. A zero-value Filter matches all entities of Kind subject
// to the Page limit.
type ListOp struct {
	Kind   Kind   `json:"kind"`
	Filter Filter `json:"filter"`
	Page   Page   `json:"page"`
}

// BatchUpdateOp updates many entities matching Filter in a single call.
// Filter MUST contain at least one predicate; providers MUST return
// ErrInvalid for an empty filter. This is a deliberate guard against the
// "update everything" footgun.
//
// Data semantics match UpdateOp: present keys are written, absent keys
// are unchanged.
type BatchUpdateOp struct {
	Kind   Kind           `json:"kind"`
	Filter Filter         `json:"filter"`
	Data   map[string]any `json:"data"`
}

// ActionOp expresses an intent to run a plugin-defined operation against a
// single referenced entity. Action names and Data fields are plugin-owned;
// the host validates only that Ref and Action are non-empty before routing.
//
// IfMatchVersion has the same semantics as UpdateOp.IfMatchVersion.
type ActionOp struct {
	Ref            Ref            `json:"ref"`
	Action         string         `json:"action"`
	Data           map[string]any `json:"data,omitempty"`
	IfMatchVersion string         `json:"if_match_version,omitempty"`
}

// ActionResult is the generic result shape for ActionProvider. Providers
// use Record when the operation changes or returns the referenced entity;
// Data carries plugin-defined output for operations that return another
// shape. Version may carry a post-action OCC token when Record is omitted.
type ActionResult struct {
	Ref     Ref            `json:"ref,omitempty"`
	Record  *Record        `json:"record,omitempty"`
	Data    map[string]any `json:"data,omitempty"`
	Version string         `json:"version,omitempty"`
}
