package daemonproto

import (
	"encoding/json"
)

const (
	LandVerificationCapability   = "landing:verification-v1"
	MethodLandVerificationPlan   = "land_verification_plan"
	MethodLandVerificationStatus = "land_verification_status"
)

type LandVerificationRequest struct {
	Prepared GitLandPrepareResponse `json:"prepared"`
	Workflow string                 `json:"workflow,omitempty"`
	Fallback string                 `json:"fallback,omitempty"`
	Gates    []string               `json:"gates"`
}

type LandVerificationPlan struct {
	OperationID  string `json:"operation_id"`
	CandidateOID string `json:"candidate_oid"`
	TreeOID      string `json:"tree_oid"`
	Digest       string `json:"policy_digest"`
	Gate         string `json:"gate"`
}

type LandVerificationEvidence struct {
	Landing LandVerificationRequest `json:"landing"`
	Digest  string                  `json:"policy_digest"`
}

type LandVerificationStatus struct {
	OperationID string `json:"operation_id"`
	Drained     *bool  `json:"drained"`
}

func validLandVerification(req LandVerificationRequest) bool {
	p := req.Prepared
	raw, err := json.Marshal(p.GitLandPrepareRequest)
	if err != nil {
		return false
	}
	if _, err = DecodeGitLandPrepareRequest(raw); err != nil {
		return false
	}
	raw, err = json.Marshal(p)
	if err != nil {
		return false
	}
	if _, err = DecodeGitLandPrepareResponse(raw, p.GitLandPrepareRequest); err != nil {
		return false
	}
	if p.VerificationRoot == "" || len(req.Workflow) > 128 || len(req.Fallback) > 1<<20 || len(req.Gates) > 1024 {
		return false
	}
	for _, name := range req.Gates {
		if !gitLandText(name) {
			return false
		}
	}
	return true
}

func DecodeLandVerificationRequest(raw json.RawMessage) (LandVerificationRequest, error) {
	return decodeGitLand(raw, validLandVerification, CodeInvalidParams)
}

func DecodeLandVerificationEvidence(raw json.RawMessage) (LandVerificationEvidence, error) {
	return decodeGitLand(raw, func(e LandVerificationEvidence) bool {
		return validLandVerification(e.Landing) && len(e.Digest) == 64 && gitLandOID.MatchString(e.Digest)
	}, CodeInvalidParams)
}

func DecodeLandVerificationPlan(raw json.RawMessage, req LandVerificationRequest) (LandVerificationPlan, error) {
	return decodeGitLand(raw, func(p LandVerificationPlan) bool {
		return p.OperationID == req.Prepared.OperationID && p.CandidateOID == req.Prepared.CandidateOID &&
			p.TreeOID == req.Prepared.CandidateTreeOID && len(p.Digest) == 64 && gitLandOID.MatchString(p.Digest) && gitLandText(p.Gate)
	}, "INVALID_RESULT")
}

func DecodeLandVerificationStatus(raw json.RawMessage, req LandVerificationRequest) (LandVerificationStatus, error) {
	return decodeGitLand(raw, func(s LandVerificationStatus) bool {
		return s.OperationID == req.Prepared.OperationID && s.Drained != nil
	}, "INVALID_RESULT")
}
