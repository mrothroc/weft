package model

import "time"

// Review type constants.
const (
	ReviewTypeDesign = "design"
	ReviewTypeCode   = "code"
	ReviewTypePlan   = "plan"
)

// Review verdict constants. ReviewVerdictEscalate was added in an earlier
// change to mirror the host's internal/model/review_result.go verdict
// whitelist. The plugin-internal sqlite schema was widened at the same time
// (migration v32->v33) so writes of this verdict no longer trip the SQLite
// CHECK constraint.
const (
	ReviewVerdictApproved                     = "approved"
	ReviewVerdictNeedsRevision                = "needs_revision"
	ReviewVerdictEscalate                     = "escalate"
	ReviewVerdictRejected                     = "rejected"
	ReviewVerdictStructuralPreconditionPassed = "structural_precondition_passed"
	ReviewVerdictUnableToEvaluate             = "unable_to_evaluate"
)

// ReviewResult represents a stored review outcome for offline reference.
//
// ReleaseID/SourceSHA/Title/Content/Score/AgentName fields were added in
// an earlier change to mirror the host's internal/model/review_result.go
// shape. ReleaseID + SourceSHA are persisted by the plugin-internal sqlite
// store (release_id + source_sha columns added by the v28->v29 migration).
// Title/Content/Score/AgentName are model-only mirror fields — the
// plugin-internal sqlite store does not persist them (matches the host's
// local-mode behavior, where these fields are populated at the service layer
// and round-trip through the cloud BFF wire envelope but are not stored in
// the local SQLite review_results table).
//
// ReleaseID is nullable + additive (no FK; releases may be archived
// independently of their review evidence).
// SourceSHA is the hex-encoded fingerprint of the bytes the reviewer
// analyzed, populated by code reviews so the release_shipped gate can
// detect stale-snapshot drift (review's source_sha != release's current
// source_sha).
type ReviewResult struct {
	ID           string    `json:"id"`
	TaskID       string    `json:"task_id"`
	ReleaseID    string    `json:"release_id,omitempty"`
	ReviewType   string    `json:"review_type"` // design, code, plan
	Verdict      string    `json:"verdict"`     // approved, needs_revision, escalate, rejected
	EvidenceJSON string    `json:"evidence_json,omitempty"`
	FindingsJSON string    `json:"findings_json"`
	Title        string    `json:"title,omitempty"`
	Content      string    `json:"content,omitempty"`
	Score        float64   `json:"score,omitempty"`
	AgentName    string    `json:"agent_name,omitempty"`
	SourceSHA    string    `json:"source_sha,omitempty"`
	ReviewedAt   time.Time `json:"reviewed_at"`
	CreatedAt    time.Time `json:"created_at"`
}

// CreateReviewResult holds the fields required to store a new review result.
//
// Mirrors the host's internal/model/review_result.go CreateReviewResult
// shape so the plugin-internal service.ReviewResultService.CacheResult
// can accept the full upstream review envelope including AgentName/Title/Content/
// Score/SourceSHA/Tags metadata. Tags carries the JSON metadata blob
// the host service composes for cross-mode review-result lookups
// (kind, title, content, review_type, verdict, findings_json, score)
// and is not persisted as a separate column locally — matches host
// local-mode semantics.
type CreateReviewResult struct {
	TaskID       string  `json:"task_id"`
	ReleaseID    string  `json:"release_id,omitempty"`
	ReviewType   string  `json:"review_type"`
	Verdict      string  `json:"verdict"`
	EvidenceJSON string  `json:"evidence_json,omitempty"`
	FindingsJSON string  `json:"findings_json"`
	AgentName    string  `json:"agent_name"`
	Title        string  `json:"title,omitempty"`
	Content      string  `json:"content,omitempty"`
	Score        float64 `json:"score,omitempty"`
	SourceSHA    string  `json:"source_sha,omitempty"`
	Tags         string  `json:"tags,omitempty"`
}

// HasTaskCodeEvidence identifies evidence reserved for the task code reviewer.
func (r CreateReviewResult) HasTaskCodeEvidence() bool {
	return r.TaskID != "" && r.ReviewType == ReviewTypeCode && r.EvidenceJSON != ""
}
