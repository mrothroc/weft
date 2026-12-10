package model

import "time"

// Epic represents a high-level grouping of user journeys within a project.
type Epic struct {
	ID                 string     `json:"id"`
	ProjectID          string     `json:"project_id"`
	Name               string     `json:"name"`
	Description        string     `json:"description"`
	Status             string     `json:"status"`
	Priority           int        `json:"priority"`
	DueDate            *time.Time `json:"due_date"`
	AcceptanceCriteria string     `json:"acceptance_criteria"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// CreateEpic holds the fields required to create a new epic.
type CreateEpic struct {
	ProjectID          string     `json:"project_id"`
	Name               string     `json:"name"`
	Description        string     `json:"description,omitempty"`
	Status             string     `json:"status,omitempty"`
	Priority           int        `json:"priority,omitempty"`
	DueDate            *time.Time `json:"due_date,omitempty"`
	AcceptanceCriteria string     `json:"acceptance_criteria,omitempty"`
}

// UpdateEpic holds optional fields for updating an epic.
// A nil pointer means "don't change this field".
// DueDate uses a double pointer: nil means don't change,
// non-nil pointing to nil means clear the value,
// non-nil pointing to a value means set it.
type UpdateEpic struct {
	Name               *string     `json:"name,omitempty"`
	Description        *string     `json:"description,omitempty"`
	Status             *string     `json:"status,omitempty"`
	AcceptanceCriteria *string     `json:"acceptance_criteria,omitempty"`
	Priority           *int        `json:"priority,omitempty"`
	DueDate            **time.Time `json:"due_date,omitempty"`

	// ExpectedUpdatedAt enables end-to-end optimistic concurrency control.
	// When set, the storage layer uses this value (instead of an internally
	// fetched updated_at) in the WHERE clause, ensuring the OCC check covers
	// the full read-validate-write window from the service layer.
	ExpectedUpdatedAt *time.Time `json:"-"`
}
