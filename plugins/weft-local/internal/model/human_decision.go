package model

// HumanDecisionRequest is the immutable question and its single terminal receipt.
type HumanDecisionRequest struct {
	TaskID           string                 `json:"task_id,omitempty"`
	RunID            string                 `json:"run_id,omitempty"`
	EscalationID     string                 `json:"escalation_id,omitempty"`
	Legacy           bool                   `json:"legacy,omitempty"`
	LegacyResolution *LegacyResolution      `json:"legacy_resolution,omitempty"`
	RecoveryRequired bool                   `json:"recovery_required,omitempty"`
	Version          int                    `json:"contract_version"`
	ID               string                 `json:"request_id"`
	ProjectID        string                 `json:"project_id"`
	SubjectKind      string                 `json:"subject_kind"`
	Question         string                 `json:"question"`
	Options          []HumanDecisionOption  `json:"options"`
	RequestedBy      string                 `json:"requested_by"`
	CreatedAt        string                 `json:"created_at"`
	UpdatedAt        string                 `json:"updated_at"`
	State            string                 `json:"state"`
	Revision         int                    `json:"-"`
	Answer           *DecisionAnswerReceipt `json:"answer,omitempty"`
	Cancellation     *DecisionCancellation  `json:"cancellation,omitempty"`
}

type LegacyResolution struct {
	Answer     string `json:"answer"`
	ResolvedBy string `json:"resolved_by"`
	ResolvedAt string `json:"resolved_at"`
}

type HumanDecisionOption struct {
	Effect string `json:"effect,omitempty"`
	Key    string `json:"key"`
	Label  string `json:"label"`
}

type DecisionAnswerReceipt struct {
	RequestID           string `json:"request_id"`
	Option              string `json:"option"`
	Note                string `json:"note"`
	DecidedBy           string `json:"decided_by"`
	Actor               string `json:"actor"`
	DecidedAt           string `json:"decided_at"`
	KnowledgeDecisionID string `json:"knowledge_decision_id"`
	Effect              string `json:"effect"`
}

type DecisionCancellation struct {
	Actor       string `json:"actor"`
	Note        string `json:"note"`
	CancelledAt string `json:"cancelled_at"`
}

type DecisionAnswerConflict struct{ RequestID, State string }

func (*DecisionAnswerConflict) Error() string { return "decision already settled" }

func (*DecisionAnswerConflict) Unwrap() error { return ErrConflict }
