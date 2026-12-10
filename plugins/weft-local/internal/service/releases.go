package service

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// ReleaseService provides business logic for release operations.
// It owns validation and delegates persistence to the store.
type ReleaseService struct {
	store          storage.ReleaseStore
	transitionGate ReleaseTransitionGate
	deferralUpdate ReleaseDeferralUpdate
}

// ReleaseServiceOption configures ReleaseService collaborators.
type ReleaseServiceOption func(*ReleaseService)

// WithReleaseTransitionGate installs the release-lifecycle transition gate
// used for status-changing updates.
func WithReleaseTransitionGate(gate ReleaseTransitionGate) ReleaseServiceOption {
	return func(s *ReleaseService) {
		s.transitionGate = gate
	}
}

// NewReleaseService creates a new ReleaseService backed by the given store.
func NewReleaseService(store storage.ReleaseStore, opts ...ReleaseServiceOption) *ReleaseService {
	s := &ReleaseService{store: store}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// SetTransitionGate installs or replaces the release-lifecycle transition gate
// after service construction.
func (s *ReleaseService) SetTransitionGate(gate ReleaseTransitionGate) {
	s.transitionGate = gate
}

func (s *ReleaseService) SetDeferralUpdate(update ReleaseDeferralUpdate) {
	s.deferralUpdate = update
}

// List returns releases matching the given filter.
func (s *ReleaseService) List(ctx context.Context, filter storage.ReleaseFilter) ([]model.Release, error) {
	return s.store.ListReleases(ctx, filter)
}

// Get returns a single release by ID.
func (s *ReleaseService) Get(ctx context.Context, id string) (*model.Release, error) {
	return s.store.GetRelease(ctx, id)
}

// Create validates input and creates a new release.
// Returns model.ErrInvalid if project_id or name is empty, or if a non-empty
// status is not a valid release status.
func (s *ReleaseService) Create(ctx context.Context, p model.CreateRelease) (*model.Release, error) {
	if p.ProjectID == "" {
		return nil, fmt.Errorf("project_id is required: %w", model.ErrInvalid)
	}
	if p.Name == "" {
		return nil, fmt.Errorf("release name is required: %w", model.ErrInvalid)
	}
	if p.Status != "" && !model.IsReleaseStatus(p.Status) {
		return nil, fmt.Errorf("invalid status %q (must be one of %q): %w", p.Status, model.ReleaseStatuses(), model.ErrInvalid)
	}
	return s.store.CreateRelease(ctx, p)
}

// Update validates input and applies a partial update to a release.
// Returns model.ErrInvalid if status is non-nil but not a valid value.
//
// When a ReleaseTransitionGate is configured, it is the single enforcement
// boundary for status-changing updates and is shared with the storage-protocol
// handler. Explicit operator bypass intent is passed via WithTransitionIntent
// and evaluated by that gate. When no gate is configured, this method preserves
// the existing fallback behavior: only explicit non-zero intent triggers the
// bare-force rejection and audit log before delegating to storage.
func (s *ReleaseService) Update(ctx context.Context, id string, p model.UpdateRelease, opts ...ReleaseUpdateOption) (*model.Release, error) {
	var cfg releaseUpdateConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	if p.Status != nil {
		if !model.IsReleaseStatus(*p.Status) {
			return nil, fmt.Errorf("invalid status %q (must be one of %q): %w", *p.Status, model.ReleaseStatuses(), model.ErrInvalid)
		}
	}
	if cfg.intent.Deferrals != nil {
		if s.deferralUpdate == nil {
			return nil, fmt.Errorf("code-review deferral audit transaction is unavailable; restore local release transition wiring: %w", model.ErrForbidden)
		}
		return s.deferralUpdate(ctx, id, p, cfg.intent)
	}
	needsGuard := p.Status != nil && (s.transitionGate != nil || !cfg.intent.IsZero())
	if needsGuard {
		current, err := s.store.GetRelease(ctx, id)
		if err != nil {
			return nil, err
		}
		if current.Status != *p.Status {
			if s.transitionGate != nil {
				if err := s.transitionGate(ctx, id, current.Status, *p.Status, cfg.intent); err != nil {
					return nil, err
				}
			} else {
				if cfg.intent.BareForceDeployRejected(current.Status, *p.Status) {
					return nil, fmt.Errorf("release %s: bare force=true is not accepted for in_progress→deployed; use allow_skip_code_review=true with operator + bypass_reason to explicitly bypass the release-scoped code-review gate: %w", id, model.ErrForbidden)
				}
				auditReleaseTransitionIntent(ctx, id, current.Status, *p.Status, cfg.intent)
			}
		}
	}
	return s.store.UpdateRelease(ctx, id, p)
}

// Delete removes a release by ID.
func (s *ReleaseService) Delete(ctx context.Context, id string) error {
	return s.store.DeleteRelease(ctx, id)
}

// Archive sets a release's status to "archived" through the gated Update boundary.
func (s *ReleaseService) Archive(ctx context.Context, id string) (*model.Release, error) {
	archived := string(model.ReleaseStatusArchived)
	return s.Update(ctx, id, model.UpdateRelease{Status: &archived})
}

// Unarchive sets a release's status back to "planned" through the gated Update boundary.
func (s *ReleaseService) Unarchive(ctx context.Context, id string) (*model.Release, error) {
	planned := string(model.ReleaseStatusPlanned)
	return s.Update(ctx, id, model.UpdateRelease{Status: &planned})
}
