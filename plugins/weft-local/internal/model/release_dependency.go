package model

import "time"

// ReleaseDependency represents a directed dependency edge between two releases.
// It means ReleaseID depends on (is blocked by) DependsOnReleaseID.
type ReleaseDependency struct {
	ID                 string    `json:"id"`
	ReleaseID          string    `json:"release_id"`
	DependsOnReleaseID string    `json:"depends_on_release_id"`
	CreatedAt          time.Time `json:"created_at"`
}

// CreateReleaseDependency holds the fields required to create a new release dependency.
type CreateReleaseDependency struct {
	ReleaseID          string `json:"release_id"`
	DependsOnReleaseID string `json:"depends_on_release_id"`
}

// ReleaseDependencyFilter specifies criteria for listing release dependencies.
type ReleaseDependencyFilter struct {
	ReleaseID          string
	DependsOnReleaseID string
}
