package releases

import (
	"context"
	"fmt"
	"time"
)

// Handler is the shared releases implementation backing every release
// MCP op (Create, Get, Update, List, Delete, Archive, Unarchive,
// AddDep, RemoveDep, ListDeps). Construct one per dispatch wiring;
// methods are safe for concurrent use as long as the wired stores are.
// Callers pre-parse raw "k:v,k:v" label strings via ParseLabels at the
// dispatch layer and pass the resulting []string into CreateParams /
// UpdateParams; the handler re-validates each label via ValidateLabel
// to keep storage invariants intact regardless of caller hygiene.
//
// DepStore is optional. When unwired, AddDep/RemoveDep/ListDeps
// return ErrInvalid wrapped with "release dependency storage not
// configured" so callers see a clear error rather than a nil-pointer
// panic. Hosts that do not implement release dependencies (e.g.
// minimal embedded stores) may safely leave DepStore nil.
type Handler struct {
	Store    ReleaseStore
	DepStore ReleaseDependencyStore

	// IsValidStatus is the injected release-status predicate. The local
	// plugin wires the generated model.IsReleaseStatus, cloud wires its
	// own catalog, and the predicate must be EXACT-match (no trimming or
	// case-folding). When nil, status validation fails closed with
	// "release status validation not configured", mirroring the
	// DepStore-nil precedent.
	IsValidStatus func(string) bool

	// Now returns the current time. Tests inject a fixed clock; production
	// wires time.Now. Optional — defaults to time.Now via h.now().
	Now func() time.Time
}

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

// CreateResult is the structured payload returned by Create. Callers wrap
// this in their MCP guidance shape (different on local vs cloud) but the
// shared handler is responsible for the underlying values.
type CreateResult struct {
	Release   *Release
	CreatedAt time.Time
}

// Create performs the shared create-release pipeline:
//
//  1. Validate args (project_id + name required; status defaults to
//     "planned"; labels passed through as-is when already parsed).
//  2. Call Store.CreateRelease with the normalized envelope.
//  3. Return the persisted Release with the handler's clock-captured
//     CreatedAt (the store's own CreatedAt is preferred when populated).
//
// CRITICAL: this handler enforces project_id presence at the handler
// boundary. Cloud's prior handleCreate did not read project_id from the
// params map; callers MUST normalize project_id before calling and the
// shared handler refuses empty project_id with ErrInvalid. Cloud's MCP
// schema advertises project_id as a required create parameter.
//
// Labels are passed through as-is. The shared handler's CreateParams
// always carries Labels through to the storage layer; the cloud adapter
// translates Labels into storage.CreateReleaseParams.Labels (which
// already exists on the cloud params struct — it was just not being
// populated by the earlier v2 handler).
func (h *Handler) Create(ctx context.Context, params CreateParams) (*CreateResult, error) {
	if params.ProjectID == "" {
		return nil, fmt.Errorf("project_id is required: %w", ErrInvalid)
	}
	if params.Name == "" {
		return nil, fmt.Errorf("name is required: %w", ErrInvalid)
	}

	// Default status to "planned" — matches both local
	// (internal/service/releases.go does not validate status on create;
	// the storage layer defaults) and cloud's handleCreate at
	// internal/tools/v2/releases/releases.go:667-670.
	status := params.Status
	if status == "" {
		status = "planned"
	}

	// Validate any labels passed in. Callers SHOULD use ParseLabels at
	// the dispatch layer; defensive re-validation here protects against
	// callers that bypass the parser (e.g. tests passing []string
	// directly) and ensures a single invariant: rows in storage always
	// have well-formed labels. The shared handler is the choke point.
	for _, lbl := range params.Labels {
		if err := ValidateLabel(lbl); err != nil {
			return nil, fmt.Errorf("invalid label: %w: %w", err, ErrInvalid)
		}
	}

	normalized := CreateParams{
		ProjectID:   params.ProjectID,
		Name:        params.Name,
		Description: params.Description,
		Status:      status,
		Labels:      params.Labels,
	}

	created, err := h.Store.CreateRelease(ctx, normalized)
	if err != nil {
		return nil, err
	}
	if created == nil {
		return nil, fmt.Errorf("create release: adapter returned nil release")
	}

	// Assign the fallback CreatedAt to BOTH the CreateResult wrapper AND
	// the embedded Release object. Local adapters typically consume the
	// Release field directly (not the wrapper), so without this
	// assignment the fallback was lost in those paths. The fallback path
	// is defensive — stores in practice always return a real timestamp —
	// but the doc claims the fallback applies and code should match.
	if created.CreatedAt.IsZero() {
		created.CreatedAt = h.now()
	}
	return &CreateResult{
		Release:   created,
		CreatedAt: created.CreatedAt,
	}, nil
}
