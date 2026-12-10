package model

import pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"

const (
	DesignAttestationApproved      = "APPROVED"
	DesignAttestationNeedsRevision = "NEEDS_REVISION"
	DesignApprovalAttestation      = "design_review_attestation"
	DesignApprovalGrandfathered    = "legacy_grandfathered"
)

// DesignRevision identifies the exact stored artifact, including edit/revert.
type DesignRevision struct {
	ContentSHA      string `json:"content_sha"`
	DesignUpdatedAt string `json:"design_updated_at"`
}

// DesignAttestation is append-only independent review evidence. The applied
// timestamp accounts for the design status update performed during approval.
type DesignAttestation struct {
	Sequence               int64                  `json:"sequence"`
	ID                     string                 `json:"id"`
	TaskID                 string                 `json:"task_id"`
	DesignID               string                 `json:"design_id"`
	StructuralReviewID     string                 `json:"structural_review_id"`
	ReviewerID             string                 `json:"reviewer_id"`
	ReviewerKind           string                 `json:"reviewer_kind"`
	Verdict                string                 `json:"verdict"`
	Findings               []pluginreview.Finding `json:"findings"`
	DesignRevision         DesignRevision         `json:"approval_revision"`
	AppliedDesignUpdatedAt string                 `json:"applied_design_updated_at"`
	DesignAuthor           string                 `json:"design_author"`
	TaskClaimant           string                 `json:"task_claimant"`
	CreatedAt              string                 `json:"created_at"`
}

// DesignApprovalGrandfather is a migration snapshot, never a reviewer verdict.
type DesignApprovalGrandfather struct {
	TaskID                 string         `json:"task_id"`
	DesignID               string         `json:"design_id"`
	ApprovalSource         string         `json:"approval_source"`
	CutoverSchemaVersion   int            `json:"cutover_schema_version"`
	LegacyReviewID         string         `json:"legacy_review_id"`
	DesignRevision         DesignRevision `json:"approval_revision"`
	DesignAuthor           string         `json:"design_author"`
	TaskStatusAtCutover    string         `json:"task_status_at_cutover"`
	TaskUpdatedAtAtCutover string         `json:"task_updated_at_at_cutover"`
	QualifiedStageLogID    string         `json:"qualified_stage_log_id"`
	GrandfatheredAt        string         `json:"grandfathered_at"`
}

type DesignApprovalCutover struct {
	Kind          string `json:"kind"`
	Version       int    `json:"version"`
	SchemaVersion int    `json:"schema_version"`
	Mode          string `json:"mode"`
	CreatedAt     string `json:"created_at"`
	EnrolledCount int    `json:"enrolled_count"`
}

type DesignCycleState struct {
	HasDesignOrigin       bool
	ImplementationStarted bool
}
