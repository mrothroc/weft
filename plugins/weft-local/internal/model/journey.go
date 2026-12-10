package model

import "time"

// Journey represents a user journey, optionally grouped under an epic.
type Journey struct {
	ID          string     `json:"id"`
	EpicID      string     `json:"epic_id"` // empty string means no epic
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Status      string     `json:"status"`
	Priority    int        `json:"priority"`
	DueDate     *time.Time `json:"due_date"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// CreateJourney holds the fields required to create a new journey.
type CreateJourney struct {
	EpicID      string     `json:"epic_id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Status      string     `json:"status,omitempty"`
	Priority    int        `json:"priority"`
	DueDate     *time.Time `json:"due_date,omitempty"`
}

// UpdateJourney holds optional fields for updating a journey.
// A nil pointer means "don't change this field".
// DueDate uses a double pointer: nil means don't change,
// non-nil pointing to nil means clear the value,
// non-nil pointing to a value means set it.
type UpdateJourney struct {
	EpicID      *string     `json:"epic_id,omitempty"`
	Name        *string     `json:"name,omitempty"`
	Description *string     `json:"description,omitempty"`
	Status      *string     `json:"status,omitempty"`
	Priority    *int        `json:"priority,omitempty"`
	DueDate     **time.Time `json:"due_date,omitempty"`

	// ExpectedUpdatedAt enables end-to-end optimistic concurrency control.
	// When set, the storage layer uses this value (instead of an internally
	// fetched updated_at) in the WHERE clause, ensuring the OCC check covers
	// the full read-validate-write window from the service layer.
	ExpectedUpdatedAt *time.Time `json:"-"`
}
