package daemonproto

import (
	"encoding/json"
	"wefthq.dev/weft/core/jsonstrict"
)

// Source encodes the selected bearer-free variant directly: a worker source is
// {kind,admission,entity_ref,attempt,execution_id,lease_generation,lease_reference_digest}.
// There is no second wrapper or historical scheduler authorization arm.
func OutsideDecisionSourceFromWorker(p OutsideDecisionWorkerSource) OutsideDecisionSource {
	admission := p.Admission
	return OutsideDecisionSource{Kind: "worker", Admission: &admission, EntityRef: p.EntityRef, Attempt: p.Attempt, ExecutionID: p.ExecutionID, LeaseGeneration: p.LeaseGeneration, LeaseReferenceDigest: p.LeaseReferenceDigest}
}
func OutsideDecisionSourceFromAdhoc(p OutsideDecisionAdhocSource) OutsideDecisionSource {
	return OutsideDecisionSource{Kind: "adhoc", ProviderNamespace: p.ProviderNamespace, RunID: p.RunID, EntityRef: p.EntityRef, Attempt: p.Attempt, ExecutionID: p.ExecutionID, LeaseGeneration: p.LeaseGeneration, LeaseReferenceDigest: p.LeaseReferenceDigest}
}
func (s OutsideDecisionSource) workerSource() OutsideDecisionWorkerSource {
	p := OutsideDecisionWorkerSource{Kind: s.Kind, EntityRef: s.EntityRef, Attempt: s.Attempt, ExecutionID: s.ExecutionID, LeaseGeneration: s.LeaseGeneration, LeaseReferenceDigest: s.LeaseReferenceDigest}
	if s.Admission != nil {
		p.Admission = *s.Admission
	}
	return p
}
func (s OutsideDecisionSource) adhocSource() OutsideDecisionAdhocSource {
	return OutsideDecisionAdhocSource{Kind: s.Kind, ProviderNamespace: s.ProviderNamespace, RunID: s.RunID, EntityRef: s.EntityRef, Attempt: s.Attempt, ExecutionID: s.ExecutionID, LeaseGeneration: s.LeaseGeneration, LeaseReferenceDigest: s.LeaseReferenceDigest}
}
func (s OutsideDecisionSource) MarshalJSON() ([]byte, error) {
	// Validate the entire union before choosing a variant so local invalid values
	// cannot hide fields belonging to the unselected variant.
	if !validOutsideSource(s) {
		return json.Marshal(struct {
			Kind string `json:"kind"`
		}{s.Kind})
	}
	if s.Kind == "worker" {
		return json.Marshal(s.workerSource())
	}
	return json.Marshal(s.adhocSource())
}
func (s *OutsideDecisionSource) UnmarshalJSON(raw []byte) error {
	fields, err := jsonstrict.Object(raw, []string{"kind", "admission", "provider_namespace", "entity_ref", "run_id", "attempt", "execution_id", "lease_generation", "lease_reference_digest"})
	if err != nil {
		return LifecycleInvalid("outside_decision_source")
	}
	var kind string
	if json.Unmarshal(fields["kind"], &kind) != nil {
		return LifecycleInvalid("outside_decision_source")
	}
	switch kind {
	case "worker":
		p, err := DecodeOutsideDecisionWorkerSource(raw)
		if err != nil {
			return err
		}
		*s = OutsideDecisionSourceFromWorker(p)
	case "adhoc":
		p, err := DecodeOutsideDecisionAdhocSource(raw)
		if err != nil {
			return err
		}
		*s = OutsideDecisionSourceFromAdhoc(p)
	default:
		return LifecycleInvalid("outside_decision_source")
	}
	return nil
}
