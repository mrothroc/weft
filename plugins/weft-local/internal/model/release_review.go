package model

import "time"

// Release review attempt states. An attempt is admitted with no scope digest,
// bound once to an input digest, then finalized once with a result link.
const (
	ReleaseReviewAttemptAdmitted  = "admitted"
	ReleaseReviewAttemptBound     = "bound"
	ReleaseReviewAttemptFinalized = "finalized"
)

// ReleaseReviewAttempt is one admitted per-reviewer attempt for one release and
// stable reviewer slot. Sequence is the immutable admission order.
type ReleaseReviewAttempt struct {
	Sequence       int64
	AttemptID      string
	ProjectID      string
	ReleaseID      string
	Slot           string
	OwnerPluginID  string
	OwnerSource    string
	OwnerComponent string
	AdapterVersion string
	ConfigSHA256   string
	PolicySHA256   string
	RequestSHA256  string
	InputDigest    string
	// RequestJSON is the canonical V1 request bytes bound to the attempt. It is
	// nil for a row admitted before the request was stored: its scope is unknown.
	RequestJSON []byte
	State       string
	ResultID    string
	ReusedFrom  string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// AdmitReleaseReviewAttempt is the immutable admission provenance. The input
// digest is bound later, once, after the scope resolves.
type AdmitReleaseReviewAttempt struct {
	ProjectID      string
	ReleaseID      string
	Slot           string
	OwnerPluginID  string
	OwnerSource    string
	OwnerComponent string
	AdapterVersion string
	ConfigSHA256   string
	PolicySHA256   string
}

// FinalizeReleaseReviewAttempt appends one taskless review_results row and
// links it to the attempt. It never overwrites an earlier verdict.
type FinalizeReleaseReviewAttempt struct {
	AttemptID    string
	Verdict      string
	FindingsJSON string
	EvidenceJSON string
	SourceSHA    string
	ReusedFrom   string
}
