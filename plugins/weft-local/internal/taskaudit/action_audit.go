package taskaudit

// Lifecycle events are written by the task row owner under its writer transaction.
const (
	ClaimEvent             = "claim"
	WorkEvent              = "release_checked_work"
	EndEvent               = "claim_end"
	GrandfatherEvent       = "grandfather"
	ReleaseAdditionEvent   = "release_addition_approved"
	ReleaseAdditionPurpose = "release_addition"
)

type ActionAudit struct {
	DesignApprovalChecked bool                    `json:"design_approval_checked,omitempty"`
	DesignApproval        *DesignApproval         `json:"design_approval,omitempty"`
	Version               int                     `json:"version"`
	Event                 string                  `json:"event,omitempty"`
	RunEntry              string                  `json:"run_entry,omitempty"`
	ClaimedFrom           string                  `json:"claimed_from,omitempty"`
	ReleaseCheck          *ReleaseCheck           `json:"release_check,omitempty"`
	Approvals             map[string]ApprovalPair `json:"approvals,omitempty"`
	LegacySource          string                  `json:"legacy_source,omitempty"`
	ReleaseAddition       *ReleaseAddition        `json:"release_addition,omitempty"`
	Run                   *RunCompletion          `json:"run,omitempty"`
	LegacyClaimEvidence   *bool                   `json:"legacy_claim_evidence,omitempty"`
}

// RunCompletion identifies the dispatched run that completed a task. It is
// recorded on the completion (claim_end) audit row so the completing run's
// identity and delivered result are recoverable from status history.
type RunCompletion struct {
	RunID            string `json:"run_id"`
	ResultBranch     string `json:"result_branch,omitempty"`
	ResultBaseCommit string `json:"result_base_commit,omitempty"`
	ResultHeadCommit string `json:"result_head_commit,omitempty"`
}

type ReleaseCheck struct {
	ReleaseID string `json:"release_id"`
	Status    string `json:"release_status,omitempty"`
	Outcome   string `json:"outcome"`
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
}

// ReleaseAddition identifies the membership change that an approval authorized.
type ReleaseAddition struct {
	Operation     string `json:"operation"`
	FromReleaseID string `json:"from_release_id"`
	ReleaseID     string `json:"release_id"`
}

// DesignApproval records the authority observed by the lifecycle writer.
type DesignApproval struct {
	Source          string `json:"approval_source"`
	ReceiptID       string `json:"receipt_id,omitempty"`
	DesignID        string `json:"design_id,omitempty"`
	ContentSHA      string `json:"content_sha,omitempty"`
	DesignUpdatedAt string `json:"design_updated_at,omitempty"`
}

const (
	DesignApprovalNotRequired      = "not_required"
	DesignApprovalLegacyUnverified = "legacy_unverified"
)
