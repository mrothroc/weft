package model

import "time"

//go:generate go run ../../../../tools/gen-lifecycle --in ../../../../sdlc-contract/workflows/design-lifecycle.yaml --go-out design_lifecycle_generated.go --package model

// Design represents a design document attached to a task.
type Design struct {
	ID         string     `json:"id"`
	TaskID     string     `json:"task_id"`
	Content    string     `json:"content"`
	Author     string     `json:"author,omitempty"`
	Status     string     `json:"status"`
	ReviewedAt *time.Time `json:"reviewed_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// CreateDesign holds the fields required to create a new design.
type CreateDesign struct {
	TaskID  string `json:"task_id"`
	Content string `json:"content"`
	Author  string `json:"author,omitempty"`
}

// UpdateDesign holds optional fields for updating a design.
// A nil pointer means "don't change this field".
// Author is deliberately absent: authorship is set once at creation and must
// not be mutable through the ordinary update path, which would let an agent
// rewrite authorship to itself.
type UpdateDesign struct {
	Content    *string    `json:"content,omitempty"`
	Status     *string    `json:"status,omitempty"`
	Approver   *string    `json:"approver,omitempty"`
	ReviewedAt *time.Time `json:"reviewed_at,omitempty"`

	// ExpectedUpdatedAt enables end-to-end optimistic concurrency control.
	// When set, the storage layer uses this value (instead of an internally
	// fetched updated_at) in the WHERE clause, ensuring the OCC check covers
	// the full read-validate-write window from the service layer.
	ExpectedUpdatedAt *time.Time `json:"-"`
}
