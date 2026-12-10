package service

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// ReleaseDependencyService provides business logic for release dependency operations.
// It owns validation and delegates persistence to the store.
type ReleaseDependencyService struct {
	store storage.ReleaseDependencyStore
}

// NewReleaseDependencyService creates a new ReleaseDependencyService backed by the given store.
func NewReleaseDependencyService(store storage.ReleaseDependencyStore) *ReleaseDependencyService {
	return &ReleaseDependencyService{store: store}
}

// AddDependency validates the input and creates a new release dependency.
// Returns model.ErrInvalid if release_id or depends_on_release_id is empty,
// or if they are the same (self-dependency), or if adding the dependency
// would create a cycle.
func (s *ReleaseDependencyService) AddDependency(ctx context.Context, p model.CreateReleaseDependency) (*model.ReleaseDependency, error) {
	if p.ReleaseID == "" {
		return nil, fmt.Errorf("release_id is required: %w", model.ErrInvalid)
	}
	if p.DependsOnReleaseID == "" {
		return nil, fmt.Errorf("depends_on_release_id is required: %w", model.ErrInvalid)
	}
	if p.ReleaseID == p.DependsOnReleaseID {
		return nil, fmt.Errorf("a release cannot depend on itself: %w", model.ErrInvalid)
	}

	// Check for cycles before creating.
	hasCycle, err := s.store.HasReleaseDependencyCycle(ctx, p.ReleaseID, p.DependsOnReleaseID)
	if err != nil {
		return nil, fmt.Errorf("checking for cycles: %w", err)
	}
	if hasCycle {
		return nil, fmt.Errorf("dependency %s -> %s would create a cycle: %w", p.ReleaseID, p.DependsOnReleaseID, model.ErrInvalid)
	}

	return s.store.CreateReleaseDependency(ctx, p)
}

// RemoveDependency validates the ID and deletes a release dependency.
// Returns model.ErrInvalid if id is empty.
// Returns model.ErrNotFound if no dependency exists with the given ID.
func (s *ReleaseDependencyService) RemoveDependency(ctx context.Context, id string) error {
	if id == "" {
		return fmt.Errorf("id is required: %w", model.ErrInvalid)
	}
	return s.store.DeleteReleaseDependency(ctx, id)
}

// ListDependencies returns release dependencies matching the given filter.
func (s *ReleaseDependencyService) ListDependencies(ctx context.Context, filter storage.ReleaseDependencyFilter) ([]model.ReleaseDependency, error) {
	return s.store.ListReleaseDependencies(ctx, filter)
}
