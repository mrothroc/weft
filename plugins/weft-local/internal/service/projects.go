package service

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// ProjectService provides business logic for project operations.
// It owns validation and ID generation. Both CLI and MCP call these methods.
type ProjectService struct {
	store storage.ProjectStore
}

// NewProjectService creates a new ProjectService backed by the given store.
func NewProjectService(store storage.ProjectStore) *ProjectService {
	return &ProjectService{store: store}
}

// List returns projects matching the given filter.
func (s *ProjectService) List(ctx context.Context, filter storage.ProjectFilter) ([]model.Project, error) {
	return s.store.ListProjects(ctx, filter)
}

// Get returns a single project by ID.
func (s *ProjectService) Get(ctx context.Context, id string) (*model.Project, error) {
	return s.store.GetProject(ctx, id)
}

// Create validates input, generates an ID, and creates a new project.
// Returns model.ErrInvalid if the name is empty or priority is unrecognized.
func (s *ProjectService) Create(ctx context.Context, p model.CreateProject) (*model.Project, error) {
	if p.Name == "" {
		return nil, fmt.Errorf("project name is required: %w", model.ErrInvalid)
	}
	if err := validateProjectPriority(p.Priority); err != nil {
		return nil, err
	}
	return s.store.CreateProject(ctx, p)
}

// Update validates input and applies a partial update to a project.
// Returns model.ErrInvalid if status or priority is non-nil but outside
// the allowed vocabulary.
func (s *ProjectService) Update(ctx context.Context, id string, p model.UpdateProject) (*model.Project, error) {
	if p.Status != nil {
		switch *p.Status {
		case "active", "archived":
			// valid
		default:
			return nil, fmt.Errorf("invalid status %q (must be \"active\" or \"archived\"): %w", *p.Status, model.ErrInvalid)
		}
	}
	if p.Priority != nil {
		if err := validateProjectPriority(*p.Priority); err != nil {
			return nil, err
		}
	}
	return s.store.UpdateProject(ctx, id, p)
}

// validateProjectPriority enforces the same priority vocabulary used by
// tasks ("critical","high","medium","low"). Empty is permitted at the
// service boundary because the storage layer applies the schema default.
func validateProjectPriority(priority string) error {
	switch priority {
	case "", "critical", "high", "medium", "low":
		return nil
	default:
		return fmt.Errorf("invalid priority %q (must be one of critical, high, medium, low): %w", priority, model.ErrInvalid)
	}
}

// Delete removes a project by ID.
func (s *ProjectService) Delete(ctx context.Context, id string) error {
	return s.store.DeleteProject(ctx, id)
}
