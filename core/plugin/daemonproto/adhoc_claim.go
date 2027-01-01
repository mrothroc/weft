package daemonproto

import "strings"

// CapabilityAdhocClaim opts a daemon into reporting the claim made by reserve.
const CapabilityAdhocClaim = "daemon:adhoc-claim-v1"

type ClaimHandoff struct {
	Actor  string `json:"actor"`
	Reason string `json:"reason"`
}

func (h ClaimHandoff) Valid() bool {
	return strings.TrimSpace(h.Actor) != "" && strings.TrimSpace(h.Reason) != ""
}

type AdhocClaimPolicy struct {
	Version int           `json:"version"`
	Handoff *ClaimHandoff `json:"handoff,omitempty"`
}

type ClaimAssessment struct {
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

type AdhocClaimResult struct {
	Version    int              `json:"version"`
	Performed  bool             `json:"performed"`
	Assessment *ClaimAssessment `json:"assessment,omitempty"`
}

func validClaimReceipt(policy *AdhocClaimPolicy, r AdhocEffectReceipt) bool {
	result := r.ClaimResult
	if policy == nil || r.Phase == "refused" {
		return result == nil
	}
	if result == nil || result.Version != policy.Version {
		return false
	}
	a := result.Assessment
	if !result.Performed {
		return policy.Handoff == nil && a == nil
	}
	return a != nil && strings.TrimSpace(a.Outcome) != "" && strings.TrimSpace(a.Reason) != ""
}
