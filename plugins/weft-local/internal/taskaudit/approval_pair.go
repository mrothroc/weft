package taskaudit

import "strings"

// ApprovalPair is the attribution and reason for one audited action. Callers
// supply the wire field names and history purpose, and own policy and persistence.
type ApprovalPair struct {
	ApprovedBy string `json:"approved_by"`
	Reason     string `json:"reason"`
}

type IncompleteApprovalPairError struct {
	ApproverField string
	ReasonField   string
}

func (e *IncompleteApprovalPairError) Error() string {
	return e.ApproverField + " and " + e.ReasonField + " are both required together"
}

// Normalize trims the two values and refuses a pair with only one value.
func (p ApprovalPair) Normalize(approverField, reasonField string) (ApprovalPair, error) {
	p.ApprovedBy = strings.TrimSpace(p.ApprovedBy)
	p.Reason = strings.TrimSpace(p.Reason)
	if (p.ApprovedBy == "") != (p.Reason == "") {
		return ApprovalPair{}, &IncompleteApprovalPairError{ApproverField: approverField, ReasonField: reasonField}
	}
	return p, nil
}

// Entry supplies a purpose-keyed status history entry for a consumed approval.
func (p ApprovalPair) Entry(purpose string) map[string]ApprovalPair {
	return map[string]ApprovalPair{purpose: p}
}
