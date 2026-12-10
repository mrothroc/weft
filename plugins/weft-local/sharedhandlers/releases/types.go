package releases

import (
	"errors"
	"time"
)

// Release is the shared handler's neutral release view. Adapters translate
// from their native model.Release / domain.Release into this struct on read
// and from CreateParams on write. The fields are the subset the handler
// reasons about for create — body text + labels + lifecycle stamps.
//
// Both local model.Release and cloud domain.Release carry richer fields
// (ReviewedAt, SourceSHA, ReleaseType, ReleasePhase, etc.) that the spike
// does not unify; the adapter passes them through opaquely on the create
// response by re-reading the row when necessary.
type Release struct {
	ID          string
	ProjectID   string
	Name        string
	Description string
	Status      string
	Labels      []string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// CreateParams is the neutral envelope a caller passes to Handler.Create.
// Cloud's storage.CreateReleaseParams carries additional optional fields
// (TargetDate, ReleaseType, ReleasePhase, PredecessorReleaseID) that the
// shared handler does NOT thread today — those remain in the cloud-only
// dispatch path and continue to be passed through the existing v2 surface
// for create. The fields here are the union local supports today.
type CreateParams struct {
	ProjectID   string
	Name        string
	Description string
	// Status defaults to "planned" when empty (matches both local +
	// cloud handler defaults).
	Status string
	// Labels is the validated, parsed label list. The MCP dispatch layer
	// is responsible for parsing the raw "k:v,k:v" string via
	// ParseLabels before calling; the shared handler validates the
	// final list shape but does not re-parse strings.
	Labels []string
}

// UpdateParams is the neutral envelope for Handler.Update. Pointer
// fields encode tri-state: nil = "do not touch", non-nil = "set to this
// value" (including empty string, which clears the field — closes
// releases-sb-7 by construction). ID is required; at least one
// non-nil field must be set or Update returns ErrInvalid.
//
// Status, when non-nil, is validated by the handler and must be one of
// the canonical release statuses. The Labels pointer carries the
// already-parsed label list (the dispatch layer parses the raw
// "k:v,k:v" string via ParseLabels before constructing UpdateParams).
//
// AcceptanceCriteria is retained on the envelope only so the handler can
// detect and REJECT a caller that still sends it (no release-level
// acceptance column exists on any backend — see Handler.Update and
// doc.go releases-sb-8). A non-nil value yields ErrInvalid.
type UpdateParams struct {
	ID                 string
	Name               *string
	Description        *string
	Status             *string
	ProjectID          *string
	Labels             *[]string
	AcceptanceCriteria *string
}

// ListFilter is the neutral envelope for Handler.List. The MCP dispatch
// layer normalizes the caller-side filter shape (cloud's `status_filter`
// vs local's `status`) onto this single envelope before calling — closes
// releases-sb-2 by construction. Multi-status filtering is supported by
// passing a comma-separated string via StatusFilter; the handler splits
// and validates each value.
type ListFilter struct {
	ProjectID       string
	StatusFilter    string // comma-separated list, e.g. "planned,in_progress"
	Label           string // exact-match filter on a single label
	IncludeArchived bool
	Limit           int
	Offset          int
}

// ReleaseDependency is the neutral envelope a caller receives back from
// dependency operations. IDs are strings at this boundary; cloud's
// int64 IDs are parsed and re-emitted by the cloud adapter. Created
// is "the dependency was created on this call" (vs "already existed");
// duplicate is the inverse — both are emitted by AddDep so the MCP
// guidance layer can render the right user-facing message.
type ReleaseDependency struct {
	ID                 string
	ReleaseID          string
	DependsOnReleaseID string
	DependencyType     string
	Description        string
	CreatedAt          time.Time
}

// CreateDependencyParams is the neutral envelope for AddDep.
type CreateDependencyParams struct {
	ReleaseID          string
	DependsOnReleaseID string
	DependencyType     string
	Description        string
}

// ListDependenciesParams is the neutral envelope for ListDeps.
type ListDependenciesParams struct {
	ReleaseID string
	Direction string // "blocked_by" | "blocks" | "all" (default "all")
}

// DeleteDependencyParams is the neutral envelope for RemoveDep. Either
// DependencyID (when known) OR ReleaseID+DependsOnReleaseID (lookup
// by edge) must be set. The handler resolves edge-based lookups via
// ListReleaseDependencies before calling DeleteReleaseDependency.
type DeleteDependencyParams struct {
	DependencyID       string
	ReleaseID          string
	DependsOnReleaseID string
}

// Shared sentinel errors. Adapters MUST wrap their native errors to one of
// these so the shared handler can render consistent guidance regardless of
// backend.
var (
	ErrInvalid  = errors.New("invalid argument")
	ErrConflict = errors.New("conflict")
	ErrNotFound = errors.New("release not found")
	// ErrForbidden matches the tasks/designs sharedhandlers wording and closes the releases gap.
	ErrForbidden = errors.New("forbidden")
)
