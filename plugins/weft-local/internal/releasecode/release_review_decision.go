package releasecode

import "time"

// Release review decision outcomes recorded by the deploy gate. They mirror the
// released release_review_decisions.outcome CHECK constraint. A version 2 pass
// writes exactly one approved row; an audited release-wide bypass writes one
// bypassed row. A refusal never writes a row.
const (
	ReleaseReviewDecisionApproved = "approved"
	ReleaseReviewDecisionBypassed = "bypassed"
)

// ReleaseReviewDecisionDraft is the accepted version 2 deploy decision the gate
// returns as an annotation. The release status write and this row commit in one
// transaction; the writer stamps DecidedAt.
type ReleaseReviewDecisionDraft struct {
	ReleaseID         string
	Target            string
	HeadCommit        string
	PolicySHA256      string
	SelectedResultIDs []string
	Outcome           string
	Reasons           []string
	Operator          string
	BypassReason      string
}

// ReleaseReviewDecision is one persisted deploy-time release review decision.
// Sequence is assigned by the store; the writer leaves it zero.
type ReleaseReviewDecision struct {
	Sequence          int64
	ReleaseID         string
	Target            string
	HeadCommit        string
	PolicySHA256      string
	SelectedResultIDs []string
	Outcome           string
	Reasons           []string
	Operator          string
	BypassReason      string
	DecidedAt         time.Time
}
