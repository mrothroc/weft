package daemonproto

import (
	"encoding/json"

	"wefthq.dev/weft/core/plugin/transport"
)

const (
	AdmissionReasonTaskMissing          = "task_missing"
	AdmissionReasonTaskStateUnavailable = "task_state_unavailable"
	AdmissionReasonTaskHoldConflict     = "task_hold_conflict"
)

func ValidDispatchAdmissionPolicyReason(reason string) bool {
	return reason == AdmissionReasonTaskMissing || reason == AdmissionReasonTaskStateUnavailable || reason == AdmissionReasonTaskHoldConflict
}

type DispatchAdmissionPolicyRefusal struct {
	ErrorKind          string                   `json:"error_kind"`
	Reason             string                   `json:"reason"`
	Binding            DispatchLifecycleBinding `json:"binding"`
	Generation         string                   `json:"generation"`
	ClaimID            string                   `json:"claim_id"`
	AcceptanceEffectID string                   `json:"acceptance_effect_id"`
	RequestDigest      string                   `json:"request_digest"`
}

func DecodeDispatchAdmissionPolicyRefusal(pe *transport.ProtocolError, expected DispatchAdmissionPolicyRefusal) (DispatchAdmissionPolicyRefusal, error) {
	var p DispatchAdmissionPolicyRefusal
	if pe == nil || !pe.HasValidatedErrorEvidence() || pe.Code != transport.ProtocolCodeConflict {
		return p, LifecycleInvalid("policy_error")
	}
	raw, err := json.Marshal(pe.Details)
	if err != nil {
		return p, LifecycleInvalid("policy_details")
	}
	p, err = decodeLifecycle[DispatchAdmissionPolicyRefusal](raw)
	if err != nil {
		return p, err
	}
	if !validPolicyRefusal(p) || p.Binding != expected.Binding || p.Generation != expected.Generation || p.ClaimID != expected.ClaimID || p.AcceptanceEffectID != expected.AcceptanceEffectID || p.RequestDigest != expected.RequestDigest {
		return p, LifecycleInvalid("policy_binding")
	}
	return p, nil
}
func validPolicyRefusal(p DispatchAdmissionPolicyRefusal) bool {
	if p.ErrorKind != ErrorKindAdmissionPolicyRefused || !ValidLifecycleBinding(p.Binding) || !ValidLifecycleGeneration(p.Generation) || !ValidLifecycleID(p.ClaimID) || !ValidLifecycleID(p.AcceptanceEffectID) || !ValidLifecycleDigest(p.RequestDigest) {
		return false
	}
	return ValidDispatchAdmissionPolicyReason(p.Reason)
}
func EncodeDispatchAdmissionPolicyRefusal(p DispatchAdmissionPolicyRefusal) (*transport.ProtocolError, error) {
	if !validPolicyRefusal(p) {
		return nil, LifecycleInvalid("policy_shape")
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, LifecycleInvalid("policy_encoding")
	}
	var details map[string]any
	if json.Unmarshal(raw, &details) != nil {
		return nil, LifecycleInvalid("policy_encoding")
	}
	return &transport.ProtocolError{Code: transport.ProtocolCodeConflict, Message: "dispatch admission policy refused", Details: details}, nil
}
