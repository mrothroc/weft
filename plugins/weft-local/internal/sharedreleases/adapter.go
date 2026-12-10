// Package sharedreleases wires the local ReleaseService internals into
// the pkg/handlers/releases shared handler so the local MCP path and the
// cloud MCP path are structurally identical for the initial proof
// operation (create).
// UPDATE status transitions route through the gated UpdateFunc, failing
// closed when that production seam is not wired.
//
// What this package does NOT do: it does not replace ReleaseService.Create
// for non-MCP callers (entityservice, CLI). Those keep going through
// ReleaseService directly. The local ReleasesTool opt-in routes create
// through the shared handler so the cross-mode behavioral guarantee is
// maintained at the MCP boundary — which is where the user-facing
// divergences were observed.
//
// Once the investigation verdict is recorded, the follow-up will collapse
// ReleaseService.Create onto the shared handler so every caller uses the
// same pipeline. That refactor touches several callers and is
// intentionally scoped out of this initial phase; the MCP path is the critical
// surface for the divergence audit.
package sharedreleases

import (
	"context"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedadapter"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/releases"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// LocalDeps groups the concrete local stores the adapter translates into
// the shared-handler interfaces. ReleaseStore is required; without it
// the handler cannot persist a release. ReleaseDependencyStore is
// optional — when nil, the shared handler's dep ops return ErrInvalid
// with a "release dependency storage not configured" message.
type LocalDeps struct {
	ReleaseStore storage.ReleaseStore
	DepStore     storage.ReleaseDependencyStore
	// UpdateFunc is the status-transition update seam. Production MUST wire
	// this to the gated ReleaseService.Update so release status transitions
	// run the ReleaseTransitionGate (release_shipped). When nil,
	// status-changing updates fail closed.
	UpdateFunc func(ctx context.Context, id string, p model.UpdateRelease) (*model.Release, error)
}

// New builds a shared-handler-backed adapter using local stores.
func New(d LocalDeps) *shared.Handler {
	h := &shared.Handler{
		Store:         &localStore{releases: d.ReleaseStore, updateFunc: d.UpdateFunc},
		IsValidStatus: model.IsReleaseStatus,
		Now:           time.Now,
	}
	if d.DepStore != nil {
		h.DepStore = &localDepStore{deps: d.DepStore}
	}
	return h
}

// ---- ReleaseStore adapter ----------------------------------------------

type localStore struct {
	releases   storage.ReleaseStore
	updateFunc func(context.Context, string, model.UpdateRelease) (*model.Release, error)
}

func (s *localStore) CreateRelease(ctx context.Context, params shared.CreateParams) (*shared.Release, error) {
	created, err := s.releases.CreateRelease(ctx, model.CreateRelease{
		ProjectID:   params.ProjectID,
		Name:        params.Name,
		Description: params.Description,
		Status:      params.Status,
		Labels:      append([]string(nil), params.Labels...),
	})
	if err != nil {
		return nil, wrapStorageErr(err)
	}
	return modelToShared(created), nil
}

func (s *localStore) GetRelease(ctx context.Context, id string) (*shared.Release, error) {
	rel, err := s.releases.GetRelease(ctx, id)
	if err != nil {
		return nil, wrapStorageErr(err)
	}
	return modelToShared(rel), nil
}

// UpdateRelease routes status-changing updates through the injected gated
// ReleaseService.Update seam so release_shipped/ReleaseTransitionGate remains
// the single enforcement boundary. When no gated seam is wired, status changes
// fail closed; metadata-only updates retain the raw-store fallback used by the
// shared adapter's existing translation tests.
func (s *localStore) UpdateRelease(ctx context.Context, params shared.UpdateParams) (*shared.Release, error) {
	upd := model.UpdateRelease{
		Name:        params.Name,
		Description: params.Description,
		Status:      params.Status,
		ProjectID:   params.ProjectID,
	}
	if params.Labels != nil {
		labels := append([]string(nil), (*params.Labels)...)
		upd.Labels = &labels
	}
	// AcceptanceCriteria is not modeled on internal/model.UpdateRelease
	// (no release-level acceptance column exists on any backend). The
	// shared handler rejects a non-nil AcceptanceCriteria with ErrInvalid
	// before reaching this adapter, so there is nothing to translate here.
	if s.updateFunc != nil {
		updated, err := s.updateFunc(ctx, params.ID, upd)
		if err != nil {
			return nil, wrapStorageErr(err)
		}
		return modelToShared(updated), nil
	}
	if params.Status != nil {
		return nil, fmt.Errorf("release status transitions must route through the gated ReleaseService.Update (release_shipped gate); raw-store status update is not permitted: %w", shared.ErrForbidden)
	}
	updated, err := s.releases.UpdateRelease(ctx, params.ID, upd)
	if err != nil {
		return nil, wrapStorageErr(err)
	}
	return modelToShared(updated), nil
}

func (s *localStore) ListReleases(ctx context.Context, f shared.ListFilter) ([]*shared.Release, error) {
	// The storage layer now accepts a native multi-status filter
	// (storage.ReleaseFilter.Statuses emits WHERE status IN (...)), so
	// the adapter just passes Limit/Offset through 1:1 regardless of
	// single- vs multi-status. This replaces an earlier adapter-side
	// retrieval loop that walked the storage in batches of 200 because
	// storage couldn't filter on a set natively.
	//
	// Contract preserved (TestLocalAdapter_List_MultiStatusPagination_*):
	//   - skip the first f.Offset matches before collecting.
	//   - cap collected matches at f.Limit (or unbounded when Limit<=0).
	//
	// The storage WHERE-IN clause + LIMIT/OFFSET enforce both guarantees
	// in one call.
	filter := storage.ReleaseFilter{
		ProjectID:       f.ProjectID,
		Label:           f.Label,
		IncludeArchived: f.IncludeArchived,
		Limit:           f.Limit,
		Offset:          f.Offset,
	}
	if statuses := shared.SplitStatusFilter(f.StatusFilter); len(statuses) > 0 {
		if len(statuses) == 1 {
			// Single-status fast path: keep using the Status string so
			// existing single-status callers and tests observe the
			// canonical shape (WHERE clause is identical either way).
			filter.Status = statuses[0]
		} else {
			filter.Statuses = statuses
		}
	}

	releases, err := s.releases.ListReleases(ctx, filter)
	if err != nil {
		return nil, wrapStorageErr(err)
	}
	out := make([]*shared.Release, 0, len(releases))
	for i := range releases {
		r := releases[i]
		out = append(out, modelToShared(&r))
	}
	return out, nil
}

func (s *localStore) DeleteRelease(ctx context.Context, id string) error {
	if err := s.releases.DeleteRelease(ctx, id); err != nil {
		return wrapStorageErr(err)
	}
	return nil
}

// ---- ReleaseDependencyStore adapter -------------------------------------

type localDepStore struct {
	deps storage.ReleaseDependencyStore
}

// CreateReleaseDependency honors the shared-handler contract of
// distinguishing a fresh insert from an already-existing edge.
// On a unique-constraint conflict from the local
// sqlite store (model.ErrConflict), this adapter looks up the existing
// edge via a directional list query and returns it with `created=false`.
// If the post-conflict lookup fails or the existing edge has
// disappeared (e.g. concurrent delete), the original conflict is
// propagated rather than fabricating either branch.
//
// This mirrors the cloud plugin's pre-shared-handler dependency-lookup
// pattern (handleAddDep)
// but pushed behind the shared interface so the handler stays thin
// and the recover semantics live where the storage shape is known.
func (s *localDepStore) CreateReleaseDependency(ctx context.Context, p shared.CreateDependencyParams) (*shared.ReleaseDependency, bool, error) {
	dep, err := s.deps.CreateReleaseDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          p.ReleaseID,
		DependsOnReleaseID: p.DependsOnReleaseID,
	})
	if err == nil {
		return modelDepToShared(dep), true, nil
	}
	if errors.Is(err, model.ErrConflict) {
		// Look up the existing edge so we can honor the idempotent
		// semantics promised by the shared handler. Use the dependent
		// direction filter (ReleaseID = p.ReleaseID) and match on
		// DependsOnReleaseID.
		rows, listErr := s.deps.ListReleaseDependencies(ctx, storage.ReleaseDependencyFilter{ReleaseID: p.ReleaseID})
		if listErr == nil {
			for i := range rows {
				if rows[i].DependsOnReleaseID == p.DependsOnReleaseID {
					return modelDepToShared(&rows[i]), false, nil
				}
			}
		}
		// Lookup failed or found nothing (race) — propagate the
		// original conflict; we cannot honestly claim either branch.
		return nil, false, wrapStorageErr(err)
	}
	return nil, false, wrapStorageErr(err)
}

func (s *localDepStore) ListReleaseDependencies(ctx context.Context, p shared.ListDependenciesParams) ([]*shared.ReleaseDependency, error) {
	// Local storage uses a directional filter shape (ReleaseID OR
	// DependsOnReleaseID); the shared envelope's Direction maps:
	//   "blocked_by" -> ReleaseID=p.ReleaseID  (rows where this release is the dependent)
	//   "blocks"      -> DependsOnReleaseID=p.ReleaseID (rows where this release blocks others)
	//   "all"         -> union of both
	switch p.Direction {
	case "blocked_by":
		rows, err := s.deps.ListReleaseDependencies(ctx, storage.ReleaseDependencyFilter{ReleaseID: p.ReleaseID})
		if err != nil {
			return nil, wrapStorageErr(err)
		}
		return modelDepsToShared(rows), nil
	case "blocks":
		rows, err := s.deps.ListReleaseDependencies(ctx, storage.ReleaseDependencyFilter{DependsOnReleaseID: p.ReleaseID})
		if err != nil {
			return nil, wrapStorageErr(err)
		}
		return modelDepsToShared(rows), nil
	default: // "all"
		blocked, err := s.deps.ListReleaseDependencies(ctx, storage.ReleaseDependencyFilter{ReleaseID: p.ReleaseID})
		if err != nil {
			return nil, wrapStorageErr(err)
		}
		blocks, err := s.deps.ListReleaseDependencies(ctx, storage.ReleaseDependencyFilter{DependsOnReleaseID: p.ReleaseID})
		if err != nil {
			return nil, wrapStorageErr(err)
		}
		combined := append(modelDepsToShared(blocked), modelDepsToShared(blocks)...)
		return combined, nil
	}
}

func (s *localDepStore) DeleteReleaseDependency(ctx context.Context, p shared.DeleteDependencyParams) error {
	id := p.DependencyID
	if id == "" {
		// Resolve by edge: list dependents of p.ReleaseID, match on
		// DependsOnReleaseID, take the first hit. Mirrors cloud's
		// findReleaseDependency edge-lookup pattern.
		rows, err := s.deps.ListReleaseDependencies(ctx, storage.ReleaseDependencyFilter{ReleaseID: p.ReleaseID})
		if err != nil {
			return wrapStorageErr(err)
		}
		for _, r := range rows {
			if r.DependsOnReleaseID == p.DependsOnReleaseID {
				id = r.ID
				break
			}
		}
		if id == "" {
			return fmt.Errorf("%w: release dependency not found", shared.ErrNotFound)
		}
	}
	if err := s.deps.DeleteReleaseDependency(ctx, id); err != nil {
		return wrapStorageErr(err)
	}
	return nil
}

// ToModelCreate translates the neutral shared.CreateParams back to the
// canonical plugin model.CreateRelease.
func ToModelCreate(p shared.CreateParams) model.CreateRelease {
	return model.CreateRelease{
		ProjectID:   p.ProjectID,
		Name:        p.Name,
		Description: p.Description,
		Status:      p.Status,
		Labels:      append([]string(nil), p.Labels...),
	}
}

// SharedToModelRelease converts a shared.Release back to the canonical
// model.Release for response payloads.
func SharedToModelRelease(r *shared.Release) *model.Release {
	if r == nil {
		return nil
	}
	return &model.Release{
		ID:          r.ID,
		ProjectID:   r.ProjectID,
		Name:        r.Name,
		Description: r.Description,
		Status:      r.Status,
		Labels:      append([]string(nil), r.Labels...),
		CreatedAt:   r.CreatedAt,
		UpdatedAt:   r.UpdatedAt,
	}
}

// modelDepToShared converts a single model.ReleaseDependency into the
// neutral shared.ReleaseDependency envelope.
func modelDepToShared(d *model.ReleaseDependency) *shared.ReleaseDependency {
	if d == nil {
		return nil
	}
	return &shared.ReleaseDependency{
		ID:                 d.ID,
		ReleaseID:          d.ReleaseID,
		DependsOnReleaseID: d.DependsOnReleaseID,
		CreatedAt:          d.CreatedAt,
	}
}

// modelDepsToShared converts a slice of model.ReleaseDependency rows
// into the neutral shared envelope. Returns an empty slice (not nil)
// so callers can append safely.
func modelDepsToShared(rows []model.ReleaseDependency) []*shared.ReleaseDependency {
	out := make([]*shared.ReleaseDependency, 0, len(rows))
	for i := range rows {
		r := rows[i]
		out = append(out, modelDepToShared(&r))
	}
	return out
}

// modelToShared converts a model.Release returned by the local storage
// layer into the neutral shared.Release envelope.
func modelToShared(r *model.Release) *shared.Release {
	if r == nil {
		return nil
	}
	return &shared.Release{
		ID:          r.ID,
		ProjectID:   r.ProjectID,
		Name:        r.Name,
		Description: r.Description,
		Status:      r.Status,
		Labels:      append([]string(nil), r.Labels...),
		CreatedAt:   r.CreatedAt,
		UpdatedAt:   r.UpdatedAt,
	}
}

var releaseSentinels = sharedadapter.Sentinels{
	NotFound:  shared.ErrNotFound,
	Conflict:  shared.ErrConflict,
	Invalid:   shared.ErrInvalid,
	Forbidden: shared.ErrForbidden,
}

// wrapStorageErr delegates internal/model sentinel translation to the
// shared adapter so the handler can render consistent guidance.
func wrapStorageErr(err error) error {
	return sharedadapter.WrapModelErr(err, releaseSentinels)
}
