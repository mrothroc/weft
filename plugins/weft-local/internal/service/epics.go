package service

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// EpicService provides business logic for epic operations.
// It owns validation and delegates persistence to the store.
type EpicService struct {
	store storage.EpicStore
}

// NewEpicService creates a new EpicService backed by the given store.
func NewEpicService(store storage.EpicStore) *EpicService {
	return &EpicService{store: store}
}

// List returns epics matching the given filter.
func (s *EpicService) List(ctx context.Context, filter storage.EpicFilter) ([]model.Epic, error) {
	return s.store.ListEpics(ctx, filter)
}

// Get returns a single epic by ID.
func (s *EpicService) Get(ctx context.Context, id string) (*model.Epic, error) {
	return s.store.GetEpic(ctx, id)
}

// Create validates input and creates a new epic.
// Returns model.ErrInvalid if name or project_id is empty, or if priority is out of range.
// Priority of 0 is allowed and means "use default" (the storage layer defaults to 5).
func (s *EpicService) Create(ctx context.Context, p model.CreateEpic) (*model.Epic, error) {
	if p.Name == "" {
		return nil, fmt.Errorf("epic name is required: %w", model.ErrInvalid)
	}
	if p.ProjectID == "" {
		return nil, fmt.Errorf("project_id is required: %w", model.ErrInvalid)
	}
	if p.Priority != 0 && (p.Priority < 1 || p.Priority > 10) {
		return nil, fmt.Errorf("priority must be between 1 and 10: %w", model.ErrInvalid)
	}
	return s.store.CreateEpic(ctx, p)
}

// Update validates input and applies a partial update to an epic.
// Returns model.ErrInvalid if status is non-nil but not a valid value,
// or if priority is non-nil and out of range (1-10).
func (s *EpicService) Update(ctx context.Context, id string, p model.UpdateEpic) (*model.Epic, error) {
	if p.Status != nil {
		switch *p.Status {
		case "active", "completed", "cancelled", "on_hold", "planned":
			// valid
		default:
			return nil, fmt.Errorf("invalid status %q (must be \"active\", \"completed\", \"cancelled\", \"on_hold\", or \"planned\"): %w", *p.Status, model.ErrInvalid)
		}
	}
	if p.Priority != nil {
		if *p.Priority < 1 || *p.Priority > 10 {
			return nil, fmt.Errorf("priority must be between 1 and 10: %w", model.ErrInvalid)
		}
	}
	return s.store.UpdateEpic(ctx, id, p)
}

// Delete removes an epic by ID.
func (s *EpicService) Delete(ctx context.Context, id string) error {
	return s.store.DeleteEpic(ctx, id)
}
