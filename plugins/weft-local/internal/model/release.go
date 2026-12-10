package model

import "time"

//go:generate go run ../../../../tools/gen-lifecycle --in ../../../../sdlc-contract/workflows/release-lifecycle.yaml --go-out release_lifecycle_generated.go --package model

// Release represents a versioned release within a project.
//
// This declaration is the canonical home for the Release entity. The host's
// internal/model/release.go file is a thin type-alias bridge to this
// type (see v9-entity-vertical-pattern.md §1). The SourceSHA snapshot
// narrative below was ported forward from the prior host doc-comment
// when the bridge landed; this declaration owns the canonical
// documentation.
//
// SourceSHA is the canonical fingerprint of the release's last-reviewed
// code state, persisted on the release row so the release_shipped gate's
// stale-snapshot check can compare it against the latest review's
// source_sha. Empty for releases that predate this field; the staleness
// check short-circuits to "no comparison possible" in that case (matches
// the gate's documented Empty contract — see
// plugins/weft-local/internal/gates/release_shipped.go CodeReviewEvidence).
//
// Snapshot semantics: SourceSHA is updated by
// service.ReviewResultService.CacheResult whenever a release-scoped
// code review is cached with a non-empty SourceSHA — the release's
// "current state" is the state of code the most recent release-scoped
// review analyzed. The staleness WARNING fires only when an
// out-of-band change moves the two SHAs apart (e.g. a manual
// `releases action=update source_sha=...` to mark the release as
// pointing at a newer code state, or a future deploy-time recompute
// from workspace files). In the normal review-then-deploy flow the
// SHAs match and the WARNING stays silent.
type Release struct {
	ID          string     `json:"id"`
	ProjectID   string     `json:"project_id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Status      string     `json:"status"`
	Labels      []string   `json:"labels,omitempty"`
	ReviewedAt  *time.Time `json:"reviewed_at,omitempty"`
	SourceSHA   string     `json:"source_sha,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// CreateRelease holds the fields required to create a new release.
type CreateRelease struct {
	ProjectID   string     `json:"project_id"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Status      string     `json:"status,omitempty"`
	Labels      []string   `json:"labels,omitempty"`
	ReviewedAt  *time.Time `json:"reviewed_at,omitempty"`
	SourceSHA   string     `json:"source_sha,omitempty"`
}

// UpdateRelease holds optional fields for updating a release.
// A nil pointer means "don't change this field".
//
// SourceSHA is updatable so the review-result caching path can stamp
// the canonical source_sha of the code state the most recent
// release-scoped review analyzed. See Release.SourceSHA doc for the
// snapshot semantics.
type UpdateRelease struct {
	Name        *string    `json:"name,omitempty"`
	Description *string    `json:"description,omitempty"`
	Status      *string    `json:"status,omitempty"`
	ProjectID   *string    `json:"project_id,omitempty"`
	Labels      *[]string  `json:"labels,omitempty"`
	ReviewedAt  *time.Time `json:"reviewed_at,omitempty"`
	SourceSHA   *string    `json:"source_sha,omitempty"`

	// ExpectedUpdatedAt enables end-to-end optimistic concurrency control.
	// When set, the storage layer uses this value (instead of an internally
	// fetched updated_at) in the WHERE clause, ensuring the OCC check covers
	// the full read-validate-write window from the service layer.
	ExpectedUpdatedAt *time.Time `json:"-"`
}
