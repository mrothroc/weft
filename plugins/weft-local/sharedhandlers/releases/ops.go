// Shared releases ops beyond Create. See doc.go for the package overview
// and handler.go for the Create pipeline. This file holds Update + List +
// Get + Delete + Archive + Unarchive + AddDep + RemoveDep + ListDeps.
//
// Pattern mirrors handler.go::Create exactly: each op validates its inputs
// at the handler boundary, normalizes any status/labels, delegates to the
// narrow Store interface, and returns a typed result with a translated
// shared.Release.

package releases

import (
	"context"
	"fmt"
)

// Release-status validation is injected at construction. The local
// plugin wires generated model.IsReleaseStatus, while cloud wires its
// own catalog, so the shared handler keeps exact-match semantics
// without importing either plugin's model package.
//
// statusValid reports whether s is a valid release status per the
// injected predicate. Fails closed when no predicate is wired.
func (h *Handler) statusValid(s string) (bool, error) {
	if h.IsValidStatus == nil {
		return false, fmt.Errorf("release status validation not configured: %w", ErrInvalid)
	}
	return h.IsValidStatus(s), nil
}

// statusArchived is the canonical "archived" status string. Centralised
// so Archive and Unarchive don't drift apart on the literal.
const (
	statusArchived = "archived"
	statusPlanned  = "planned"
)

// ============================ Get ============================

// Get retrieves a release by ID. Empty id -> ErrInvalid.
func (h *Handler) Get(ctx context.Context, id string) (*Release, error) {
	if id == "" {
		return nil, fmt.Errorf("id is required: %w", ErrInvalid)
	}
	rel, err := h.Store.GetRelease(ctx, id)
	if err != nil {
		return nil, err
	}
	if rel == nil {
		return nil, fmt.Errorf("get release: adapter returned nil release")
	}
	return rel, nil
}

// ============================ Update ============================

// UpdateResult wraps the post-update Release. A struct (rather than a
// bare *Release) keeps the API symmetric with CreateResult and leaves
// room for future fields (e.g. transition warnings).
type UpdateResult struct {
	Release *Release
}

// Update applies a partial update. id required; at least one non-nil
// field required; status (if non-nil) validated against the canonical
// status set.
//   - id-vs-release_id parameter normalization is the dispatch layer's
//     job; the handler takes a single ID.
//   - empty-string clearing — a non-nil pointer with empty string is
//     passed through to the store, which honors the clear-the-column
//     intent (local already does; cloud's openapi UpdateRelease body
//     sends the empty string).
//   - acceptance_criteria — NOT a supported release field. A release is a
//     grouping/versioning/lifecycle entity; acceptance criteria are
//     modeled (and persisted, and consumed by plan/review gates) on tasks
//     and epics only. There is no release-level acceptance column on any
//     backend (local model.Release / SQLite, cloud domain.Release /
//     BigQuery / Firestore), so a non-nil value was historically dropped
//     silently — write-only-to-nowhere, never read back. The handler now
//     rejects a non-nil AcceptanceCriteria with ErrInvalid so the shared
//     envelope stops overpromising the field. (User decision 2026-06-16;
//     prior "releases-sb-8" propagation only ever threaded the value to
//     the cloud BFF body — it never persisted to a column, and the
//     equivalence test asserted propagation via fakes, not persistence.)
func (h *Handler) Update(ctx context.Context, params UpdateParams) (*UpdateResult, error) {
	if params.ID == "" {
		return nil, fmt.Errorf("id is required: %w", ErrInvalid)
	}
	if params.AcceptanceCriteria != nil {
		return nil, fmt.Errorf("acceptance_criteria is not a supported release field; set acceptance criteria on tasks or epics instead: %w", ErrInvalid)
	}
	if params.Name == nil && params.Description == nil && params.Status == nil &&
		params.ProjectID == nil && params.Labels == nil {
		return nil, fmt.Errorf("at least one field must be specified for update: %w", ErrInvalid)
	}
	if params.Status != nil {
		ok, err := h.statusValid(*params.Status)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("invalid status %q: %w", *params.Status, ErrInvalid)
		}
	}
	if params.Labels != nil {
		for _, lbl := range *params.Labels {
			if err := ValidateLabel(lbl); err != nil {
				return nil, fmt.Errorf("invalid label: %w: %w", err, ErrInvalid)
			}
		}
	}

	updated, err := h.Store.UpdateRelease(ctx, params)
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, fmt.Errorf("update release: adapter returned nil release")
	}
	return &UpdateResult{Release: updated}, nil
}

// ============================ List ============================

// ListResult wraps a paginated list response. Limit/Offset are echoed
// back so the MCP guidance layer can render pagination metadata
// without re-reading the request.
type ListResult struct {
	Releases []*Release
	Limit    int
	Offset   int
	HasMore  bool
}

// defaultListLimit is the default page size when a caller does not
// specify Limit. It governs THIS shared handler's List only; it is not
// a claim about any other releases.list implementation.
const defaultListLimit = 15

// maxListLimit caps Limit so callers cannot request unbounded pages. It
// governs THIS shared handler's List only.
const maxListLimit = 1000

// List returns releases matching the normalized filter.
//   - caller-side `status` vs `status_filter` shape is reconciled at
//     the dispatch layer; the handler reads from ListFilter.StatusFilter
//     only (the canonical name).
//   - multi-status filtering happens post-fetch in the adapter when the
//     store cannot natively filter on a status set — the handler is
//     unopinionated about how the store implements the filter.
func (h *Handler) List(ctx context.Context, filter ListFilter) (*ListResult, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	// Validate statuses defensively — protects against callers that
	// bypass the dispatch-layer validation. Uses the same tokenisation
	// helper as the adapters so a status string that the adapters
	// accept is the same one the handler validates.
	for _, s := range SplitStatusFilter(filter.StatusFilter) {
		ok, err := h.statusValid(s)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("invalid status %q in status_filter: %w", s, ErrInvalid)
		}
	}

	// Fetch limit+1 so the adapter can report has_more accurately
	// without a second query. The store sees Limit=limit+1; the
	// handler trims back to limit after the call.
	probed := filter
	probed.Limit = limit + 1
	probed.Offset = offset

	releases, err := h.Store.ListReleases(ctx, probed)
	if err != nil {
		return nil, err
	}

	hasMore := len(releases) > limit
	if hasMore {
		releases = releases[:limit]
	}

	return &ListResult{
		Releases: releases,
		Limit:    limit,
		Offset:   offset,
		HasMore:  hasMore,
	}, nil
}

// ============================ Delete ============================

// Delete removes a release by ID. Empty id -> ErrInvalid.
func (h *Handler) Delete(ctx context.Context, id string) error {
	if id == "" {
		return fmt.Errorf("id is required: %w", ErrInvalid)
	}
	return h.Store.DeleteRelease(ctx, id)
}

// ============================ Archive ============================

// Archive sets a release's status to "archived" via UpdateRelease.
// Centralizing the status literal here means both modes use the same
// archived-status convention regardless of which storage backend
// they wire.
func (h *Handler) Archive(ctx context.Context, id string) (*UpdateResult, error) {
	if id == "" {
		return nil, fmt.Errorf("id is required: %w", ErrInvalid)
	}
	status := statusArchived
	return h.Update(ctx, UpdateParams{ID: id, Status: &status})
}

// ============================ Unarchive ============================

// Unarchive restores an archived release by setting status="planned".
// Mirrors local's ReleaseService.Unarchive and cloud's handleUnarchive,
// both of which reset to planned.
func (h *Handler) Unarchive(ctx context.Context, id string) (*UpdateResult, error) {
	if id == "" {
		return nil, fmt.Errorf("id is required: %w", ErrInvalid)
	}
	status := statusPlanned
	return h.Update(ctx, UpdateParams{ID: id, Status: &status})
}

// ============================ AddDep ============================

// AddDepResult wraps the created/found dependency plus a `created`
// flag so the MCP guidance layer can render different messages for
// new-dep vs already-existed.
type AddDepResult struct {
	Dependency *ReleaseDependency
	Created    bool // true when this call created the row; false when the edge already existed
}

// AddDep creates a release-to-release dependency. Returns ErrInvalid
// when DepStore is unwired, when either release ID is empty, or when
// the two IDs are the same (a release cannot depend on itself).
//
// The `created` flag on the result reflects whether THIS call inserted
// a fresh edge (true) or the adapter returned an already-existing row
// idempotently (false). The adapter is responsible for honestly
// reporting the bool per the ReleaseDependencyStore contract in
// interfaces.go; the handler only forwards the value into the result.
// An earlier change closed the prior Created=true hardcoding.
func (h *Handler) AddDep(ctx context.Context, params CreateDependencyParams) (*AddDepResult, error) {
	if h.DepStore == nil {
		return nil, fmt.Errorf("release dependency storage not configured: %w", ErrInvalid)
	}
	if params.ReleaseID == "" {
		return nil, fmt.Errorf("release_id is required: %w", ErrInvalid)
	}
	if params.DependsOnReleaseID == "" {
		return nil, fmt.Errorf("depends_on_release_id is required: %w", ErrInvalid)
	}
	if params.ReleaseID == params.DependsOnReleaseID {
		return nil, fmt.Errorf("release cannot depend on itself: %w", ErrInvalid)
	}
	dep, created, err := h.DepStore.CreateReleaseDependency(ctx, params)
	if err != nil {
		return nil, err
	}
	if dep == nil {
		return nil, fmt.Errorf("add release dependency: adapter returned nil dependency")
	}
	return &AddDepResult{Dependency: dep, Created: created}, nil
}

// ============================ RemoveDep ============================

// RemoveDep removes a release dependency. Either DependencyID OR the
// (ReleaseID, DependsOnReleaseID) pair must be specified; ErrInvalid
// otherwise.
func (h *Handler) RemoveDep(ctx context.Context, params DeleteDependencyParams) error {
	if h.DepStore == nil {
		return fmt.Errorf("release dependency storage not configured: %w", ErrInvalid)
	}
	if params.DependencyID == "" && (params.ReleaseID == "" || params.DependsOnReleaseID == "") {
		return fmt.Errorf("dependency_id or (release_id + depends_on_release_id) is required: %w", ErrInvalid)
	}
	return h.DepStore.DeleteReleaseDependency(ctx, params)
}

// ============================ ListDeps ============================

// ListDepsResult wraps the dependency list. Direction is echoed back
// for callers to render guidance without re-reading the request.
type ListDepsResult struct {
	Dependencies []*ReleaseDependency
	Direction    string
}

// ListDeps returns dependencies for a release, optionally filtered by
// direction. ReleaseID is required; Direction defaults to "all".
func (h *Handler) ListDeps(ctx context.Context, params ListDependenciesParams) (*ListDepsResult, error) {
	if h.DepStore == nil {
		return nil, fmt.Errorf("release dependency storage not configured: %w", ErrInvalid)
	}
	if params.ReleaseID == "" {
		return nil, fmt.Errorf("release_id is required: %w", ErrInvalid)
	}
	direction := params.Direction
	if direction == "" {
		direction = "all"
	}
	switch direction {
	case "all", "blocked_by", "blocks":
		// valid
	default:
		return nil, fmt.Errorf("invalid direction %q (must be all|blocked_by|blocks): %w", direction, ErrInvalid)
	}
	normalized := params
	normalized.Direction = direction
	deps, err := h.DepStore.ListReleaseDependencies(ctx, normalized)
	if err != nil {
		return nil, err
	}
	return &ListDepsResult{Dependencies: deps, Direction: direction}, nil
}
