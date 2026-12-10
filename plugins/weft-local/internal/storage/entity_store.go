package storage

import "context"

// EntityFilter defines query filters for entity listing.
type EntityFilter struct {
	// Field filters: key is field name, value is the expected value.
	// Multiple entries are ANDed together.
	Fields map[string]any

	// Pagination.
	Limit  int
	Offset int

	// Sort field and direction.
	SortBy   string
	SortDesc bool
}

// EntityStore provides generic CRUD operations on arbitrary entity types.
// Plugins declare their entity types in the bundle manifest; core creates
// the backing storage (tables/collections) from these declarations.
//
// This is the storage primitive that replaces typed interfaces like
// ProjectStore for plugin-provided entities.
type EntityStore interface {
	// CreateEntity inserts a new entity and returns its generated ID.
	CreateEntity(ctx context.Context, entityType string, data map[string]any) (string, error)

	// GetEntity retrieves an entity by type and ID.
	// Returns ErrNotFound if the entity does not exist.
	GetEntity(ctx context.Context, entityType string, id string) (map[string]any, error)

	// ListEntities returns entities matching the filter.
	ListEntities(ctx context.Context, entityType string, filter EntityFilter) ([]map[string]any, error)

	// UpdateEntity updates fields on an existing entity.
	// Only the fields present in data are updated (partial update).
	// Returns ErrNotFound if the entity does not exist.
	UpdateEntity(ctx context.Context, entityType string, id string, data map[string]any) error

	// DeleteEntity removes an entity by type and ID.
	// Returns ErrNotFound if the entity does not exist.
	DeleteEntity(ctx context.Context, entityType string, id string) error

	// EnsureEntity creates the backing storage for an entity type if it
	// doesn't exist. Called at startup from bundle.entities declarations.
	EnsureEntity(ctx context.Context, entityType string, indexes []string) error
}
