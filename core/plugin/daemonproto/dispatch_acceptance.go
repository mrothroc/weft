package daemonproto

import (
	"encoding/json"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	coreplugin "wefthq.dev/weft/core/plugin"
)

// EnqueueAdmissionFacts projects immutable queue identity from the opaque
// request. The complete original request is hashed, including unprojected data.
type EnqueueAdmissionFacts struct {
	AdmissionKey   string                `json:"admission_key"`
	Run            executor.RunAdmission `json:"run_admission"`
	TaskID         string                `json:"task_id"`
	TaskSpec       []byte                `json:"task_spec"`
	RequiredEngine string                `json:"required_engine"`
	Labels         map[string]string     `json:"labels"`
}

func DecodeEnqueueAdmissionFacts(raw json.RawMessage) (EnqueueAdmissionFacts, error) {
	return decodeEnqueueAdmissionFacts(raw, "pool")
}

// DecodePlacementEnqueueAdmissionFacts projects shared identity fields for a
// previously validated named enqueue body.
func DecodePlacementEnqueueAdmissionFacts(raw json.RawMessage, placement string) (EnqueueAdmissionFacts, error) {
	if !coreplugin.ValidPlacementName(placement) {
		return EnqueueAdmissionFacts{}, LifecycleInvalid("enqueue_identity")
	}
	return decodeEnqueueAdmissionFacts(raw, placement)
}

func decodeEnqueueAdmissionFacts(raw json.RawMessage, placement string) (EnqueueAdmissionFacts, error) {
	var p EnqueueAdmissionFacts
	if err := jsonstrict.Project(raw, &p, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)); err != nil {
		return p, LifecycleInvalid("enqueue_request")
	}
	if !ValidLifecycleID(p.AdmissionKey) || !ValidLifecycleID(p.TaskID) || p.Run.Validate() != nil || p.Run.Placement != placement || p.Run.DispatchedAt.IsZero() {
		return p, LifecycleInvalid("enqueue_identity")
	}
	return p, nil
}

// DecodeGuardedEnqueueParams is mandatory for receipt-managed provider ingress.
// DecodeEnqueueParams retains structural use for pre-contract callers; it does
// not itself grant provider submission authority.
func DecodeGuardedEnqueueParams(raw json.RawMessage) (EnqueueParams, error) {
	p, err := DecodeLifecycle[EnqueueParams](raw, nil)
	if err != nil {
		return p, err
	}
	if _, err = DecodeEnqueueParams(raw); err != nil {
		return p, LifecycleInvalid("enqueue_request")
	}
	if p.LifecycleBinding == nil || p.LifecycleHandle == nil || !ValidLifecycleBinding(*p.LifecycleBinding) || !ValidLifecycleHandle(*p.LifecycleHandle) || !ValidLifecycleID(p.AcceptanceEffectID) || !ValidLifecycleID(p.SessionOwnershipToken) || !ValidLifecycleID(p.ExpectedDedupNamespaceID) || !ValidLifecycleDigest(p.RequestDigest) {
		return p, LifecycleInvalid("acceptance_authority")
	}
	digest, err := DispatchRequestDigest(p.Request)
	if err != nil || digest != p.RequestDigest {
		return p, LifecycleInvalid("acceptance_digest")
	}
	facts, err := DecodeEnqueueAdmissionFacts(p.Request)
	if err != nil {
		return p, err
	}
	b := p.LifecycleBinding
	if b.RunID != facts.Run.RunID || b.TaskID != facts.TaskID || b.ProviderAdmissionKey != facts.AdmissionKey || b.RepoRoot != facts.Labels[PlacementLabelProjectRoot] {
		return p, LifecycleInvalid("acceptance_binding")
	}
	return p, nil
}
func DecodeGuardedEnqueueResult(raw json.RawMessage, request EnqueueParams) (EnqueueResult, error) {
	result, err := DecodeLifecycle[EnqueueResult](raw, nil)
	if err != nil {
		return result, err
	}
	facts, err := DecodeEnqueueAdmissionFacts(request.Request)
	if err != nil {
		return result, err
	}
	if _, err = DecodeEnqueueResultForNamespace(raw, facts.AdmissionKey, facts.Run, request.ExpectedDedupNamespaceID); err != nil {
		return result, LifecycleInvalid("acceptance_echo")
	}
	r := result.LifecycleReceipt
	if request.LifecycleBinding == nil || request.LifecycleHandle == nil || r == nil || !ValidLifecycleReceipt(*r) || r.Binding != *request.LifecycleBinding || r.Kind != "acceptance" || r.EffectID != request.AcceptanceEffectID || r.RequestDigest != request.RequestDigest || !LifecycleGenerationAtMost(r.AppliedGeneration, request.LifecycleHandle.Generation) {
		return result, LifecycleInvalid("acceptance_receipt")
	}
	if r.RunAdmission == nil || r.RunAdmission.RunID != facts.Run.RunID || !r.RunAdmission.DispatchedAt.Equal(facts.Run.DispatchedAt) || r.RunAdmission.Placement != facts.Run.Placement || r.RunAdmission.PredecessorRunID != facts.Run.PredecessorRunID {
		return result, LifecycleInvalid("acceptance_run")
	}
	return result, nil
}
