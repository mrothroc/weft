package service

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// JourneyService provides business logic for user journey operations.
// It owns validation and delegates persistence to the store.
type JourneyService struct {
	store storage.JourneyStore
}

// NewJourneyService creates a new JourneyService backed by the given store.
func NewJourneyService(store storage.JourneyStore) *JourneyService {
	return &JourneyService{store: store}
}

// List returns journeys matching the given filter.
func (s *JourneyService) List(ctx context.Context, filter storage.JourneyFilter) ([]model.Journey, error) {
	return s.store.ListJourneys(ctx, filter)
}

// Get returns a single journey by ID.
func (s *JourneyService) Get(ctx context.Context, id string) (*model.Journey, error) {
	return s.store.GetJourney(ctx, id)
}

// Create validates input and creates a new journey.
// Returns model.ErrInvalid if name is empty, or if priority is out of range (1-10).
// epic_id is optional (empty string allowed).
// Priority of 0 is allowed and means "use default" (the storage layer defaults to 5).
func (s *JourneyService) Create(ctx context.Context, p model.CreateJourney) (*model.Journey, error) {
	if p.Name == "" {
		return nil, fmt.Errorf("journey name is required: %w", model.ErrInvalid)
	}
	if p.Priority != 0 && (p.Priority < 1 || p.Priority > 10) {
		return nil, fmt.Errorf("priority must be between 1 and 10: %w", model.ErrInvalid)
	}
	return s.store.CreateJourney(ctx, p)
}

// Update validates input and applies a partial update to a journey.
// Returns model.ErrInvalid if status is non-nil but not a valid value,
// or if priority is non-nil and out of range (1-10).
func (s *JourneyService) Update(ctx context.Context, id string, p model.UpdateJourney) (*model.Journey, error) {
	if p.Status != nil {
		switch *p.Status {
		case "active", "completed", "cancelled", "on_hold":
			// valid
		default:
			return nil, fmt.Errorf("invalid status %q (must be \"active\", \"completed\", \"cancelled\", or \"on_hold\"): %w", *p.Status, model.ErrInvalid)
		}
	}
	if p.Priority != nil {
		if *p.Priority < 1 || *p.Priority > 10 {
			return nil, fmt.Errorf("priority must be between 1 and 10: %w", model.ErrInvalid)
		}
	}
	return s.store.UpdateJourney(ctx, id, p)
}

// Delete removes a journey by ID.
func (s *JourneyService) Delete(ctx context.Context, id string) error {
	return s.store.DeleteJourney(ctx, id)
}
