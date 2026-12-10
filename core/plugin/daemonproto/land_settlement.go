package daemonproto

import (
	"encoding/json"
)

const (
	// LandSettlementCapability names the post-landing settlement surface served
	// by the policy owner. It is a post-landing call, not a Git write method.
	LandSettlementCapability = "landing:settlement-v1"
	MethodLandSettle         = "land_settle"
)

// LandSettlementRequest carries the confirmed land evidence and the opaque,
// provider-owned owner input. The host never decodes OwnerInput: the policy
// owner resolves the named task from its own schema and recorded association.
type LandSettlementRequest struct {
	Scope            GitLandScope    `json:"scope"`
	ItemKey          string          `json:"item_key"`
	OperationID      string          `json:"operation_id"`
	Source           GitLandSource   `json:"source"`
	AppliedCommitOID string          `json:"applied_commit_oid"`
	VerifiedTreeOID  string          `json:"verified_tree_oid"`
	PolicyDigest     string          `json:"policy_digest,omitempty"`
	OwnerInput       json.RawMessage `json:"owner_input,omitempty"`
}

// LandSettlementResponse reports the provider's status decision. Disposition is
// applied, flagged or skipped. Task and Reason are provider-owned.
type LandSettlementResponse struct {
	Scope       GitLandScope `json:"scope"`
	ItemKey     string       `json:"item_key"`
	OperationID string       `json:"operation_id"`
	Disposition string       `json:"disposition"`
	Task        string       `json:"task,omitempty"`
	Reason      string       `json:"reason,omitempty"`
	NextStep    string       `json:"next_step,omitempty"`
	AuditRef    string       `json:"audit_ref,omitempty"`
}

func gitLandSourceValid(s GitLandSource) bool {
	return gitLandText(s.Repository) && gitLandRef(s.Ref) && gitLandOID.MatchString(s.BaseOID) && gitLandOID.MatchString(s.HeadOID)
}

func (r LandSettlementRequest) valid() bool {
	return r.Scope.valid() && gitLandText(r.ItemKey) && gitLandID.MatchString(r.OperationID) &&
		gitLandSourceValid(r.Source) && gitLandOID.MatchString(r.AppliedCommitOID) && gitLandOID.MatchString(r.VerifiedTreeOID) &&
		(r.PolicyDigest == "" || len(r.PolicyDigest) == 64 && gitLandOID.MatchString(r.PolicyDigest)) &&
		len(r.OwnerInput) <= 8192
}

func (r LandSettlementResponse) matches(req LandSettlementRequest) bool {
	if r.Scope != req.Scope || r.ItemKey != req.ItemKey || r.OperationID != req.OperationID {
		return false
	}
	switch r.Disposition {
	case "applied", "flagged", "skipped":
	default:
		return false
	}
	for _, text := range []string{r.Reason, r.NextStep, r.AuditRef} {
		if text != "" && !gitLandText(text) {
			return false
		}
	}
	return r.Task == "" || gitLandText(r.Task)
}

func DecodeLandSettlementRequest(raw json.RawMessage) (LandSettlementRequest, error) {
	return decodeGitLand(raw, LandSettlementRequest.valid, CodeInvalidParams)
}

func DecodeLandSettlementResponse(raw json.RawMessage, req LandSettlementRequest) (LandSettlementResponse, error) {
	return decodeGitLand(raw, func(r LandSettlementResponse) bool { return r.matches(req) }, "INVALID_RESULT")
}
