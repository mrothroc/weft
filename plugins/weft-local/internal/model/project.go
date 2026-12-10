package model

import "time"

// Project represents a managed project.
//
// Priority uses the same vocabulary as tasks ("critical","high","medium","low")
// to keep cross-entity prioritization legible. Storage defaults to "medium".
//
// ProcessName selects the per-project workflow process (e.g.
// "software-engineering", "simple-pipeline", or a user-defined process loaded
// from .weft/process.yaml). Empty string is the sentinel for "use the global
// default process" — the resolver (internal/process.ProcessResolver) interprets
// it via process.FallbackProcessName. Storage defaults to "".
type Project struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Status      string    `json:"status"`
	Priority    string    `json:"priority"`
	ProcessName string    `json:"process_name"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// CreateProject holds the fields required to create a new project.
// Status defaults to "active" and Priority defaults to "medium" server-side
// if omitted. Priority accepts "critical","high","medium","low" (matching
// task priority vocabulary).
// ProcessName defaults to empty string (resolver falls back to the global
// default process). Plugin-defined process names (e.g. "simple-pipeline") are
// validated by the resolver at claim time, not at create time, so callers
// may supply any string — unknown names surface as a process-resolve error
// when the task is first claimed.
type CreateProject struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Status      string `json:"status,omitempty"`
	Priority    string `json:"priority,omitempty"`
	ProcessName string `json:"process_name,omitempty"`
}

// UpdateProject holds optional fields for updating a project.
// A nil pointer means "don't change this field".
type UpdateProject struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
	Status      *string `json:"status,omitempty"`
	Priority    *string `json:"priority,omitempty"`
	ProcessName *string `json:"process_name,omitempty"`

	// ExpectedUpdatedAt enables end-to-end optimistic concurrency control.
	// When set, the storage layer uses this value (instead of an internally
	// fetched updated_at) in the WHERE clause, ensuring the OCC check covers
	// the full read-validate-write window from the service layer.
	ExpectedUpdatedAt *time.Time `json:"-"`
}
