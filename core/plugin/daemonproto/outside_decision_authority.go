package daemonproto

import (
	"encoding/json"
	"reflect"
	"wefthq.dev/weft/core/executor"
)

func validOutsideAdmission(p OutsideDecisionAdmissionIdentity) bool {
	return ValidLifecycleID(p.ProviderNamespace) && ValidLifecycleID(p.RepoRoot) && ValidLifecycleID(p.ProviderAdmissionKey) && ValidLifecycleID(p.RunID)
}
func validOutsideWorkerSource(p OutsideDecisionWorkerSource) bool {
	return p.Kind == "worker" && validOutsideAdmission(p.Admission) && outsideOptionalID(p.EntityRef) && p.Attempt > 0 && ValidLifecycleID(p.ExecutionID) && ValidLifecycleID(p.LeaseGeneration) && ValidLifecycleDigest(p.LeaseReferenceDigest)
}
func validOutsideAdhocSource(p OutsideDecisionAdhocSource) bool {
	return p.Kind == "adhoc" && ValidLifecycleID(p.ProviderNamespace) && outsideOptionalID(p.EntityRef) && ValidLifecycleID(p.RunID) && p.Attempt > 0 && ValidLifecycleID(p.ExecutionID) && ValidLifecycleID(p.LeaseGeneration) && ValidLifecycleDigest(p.LeaseReferenceDigest)
}
func validOutsideSource(p OutsideDecisionSource) bool {
	switch p.Kind {
	case "worker":
		return p.Admission != nil && p.ProviderNamespace == "" && p.RunID == "" && validOutsideWorkerSource(p.workerSource())
	case "adhoc":
		return p.Admission == nil && validOutsideAdhocSource(p.adhocSource())
	}
	return false
}
func (p OutsideDecisionSource) Namespace() string {
	if p.Kind == "worker" && p.Admission != nil {
		return p.Admission.ProviderNamespace
	}
	return p.ProviderNamespace
}
func (p OutsideDecisionSource) Entity() string { return p.EntityRef }
func (p OutsideDecisionSource) RunIdentity() (string, uint64, string) {
	if p.Kind == "worker" && p.Admission != nil {
		return p.Admission.RunID, p.Attempt, p.LeaseGeneration
	}
	return p.RunID, p.Attempt, p.LeaseGeneration
}

func OutsideDecisionLeaseDigest(namespace string, lease executor.LeaseRef) (string, error) {
	if !ValidLifecycleID(namespace) || !ValidLifecycleID(lease.Token) || !ValidLifecycleID(lease.Generation) {
		return "", LifecycleInvalid("outside_decision_lease")
	}
	raw, err := json.Marshal(struct {
		Domain             string `json:"domain"`
		Version            int    `json:"version"`
		AuthorityNamespace string `json:"authority_namespace"`
		Kind               string `json:"kind"`
		LeaseToken         string `json:"lease_token"`
		LeaseGeneration    string `json:"lease_generation"`
	}{"outside-decision-lease-v1", 1, namespace, "worker", lease.Token, lease.Generation})
	if err != nil {
		return "", err
	}
	return DispatchRequestDigest(raw)
}
func validOutsideWorker(p OutsideDecisionWorkerAuthority) bool {
	return validOutsideWorkerForPlacement(p, "pool")
}

func validOutsideWorkerForPlacement(p OutsideDecisionWorkerAuthority, placement string) bool {
	s := p.Source
	digest, err := OutsideDecisionLeaseDigest(s.Admission.ProviderNamespace, p.Lease)
	return validOutsideWorkerSource(s) && p.Run.Validate() == nil && p.Run.Placement == placement && p.Run.RunID == s.Admission.RunID && (p.Run.ProviderAdmissionKey == "" || p.Run.ProviderAdmissionKey == s.Admission.ProviderAdmissionKey) && p.Run.Attempt == s.Attempt && p.Run.Lease == p.Lease && p.Lease.Token == p.LeaseToken && p.Lease.Generation == s.LeaseGeneration && p.ExecutionID == s.ExecutionID && err == nil && digest == s.LeaseReferenceDigest
}
func validOutsideAdhoc(p OutsideDecisionAdhocAuthority) bool {
	raw, err := json.Marshal(p.Effect)
	if err != nil {
		return false
	}
	if _, err = DecodeAdhocEffectParams(raw); err != nil {
		return false
	}
	op := p.Effect.Operation
	s := p.Source
	digest, e := AdhocOperationDigest(op)
	claims := p.Effect.Reference.Claims
	if e != nil || claims.RequestDigest != digest || claims.AdhocEffectScope != op.Scope || !reflect.DeepEqual(claims.AdhocEffectBinding, op.AdhocEffectBinding) {
		return false
	}
	return validOutsideAdhocSource(s) && op.Kind == "escalate" && op.Scope.ProviderNamespace == s.ProviderNamespace && op.Scope.TaskRef == s.EntityRef && op.Run.RunID == s.RunID && op.Run.Attempt == s.Attempt && op.ExecutionID == s.ExecutionID && op.LeaseGeneration == s.LeaseGeneration && op.LeaseFingerprint == s.LeaseReferenceDigest
}
func validOutsideAuthority(p OutsideDecisionAuthority) bool {
	switch p.Kind {
	case "worker":
		return p.Worker != nil && p.Adhoc == nil && validOutsideWorker(*p.Worker)
	case "adhoc":
		return p.Adhoc != nil && p.Worker == nil && validOutsideAdhoc(*p.Adhoc)
	}
	return false
}
func OutsideDecisionAuthoritySource(p OutsideDecisionAuthority) (OutsideDecisionSource, error) {
	if !validOutsideAuthority(p) {
		return OutsideDecisionSource{}, LifecycleInvalid("outside_decision_authority")
	}
	if p.Kind == "worker" {
		s := p.Worker.Source
		return OutsideDecisionSourceFromWorker(s), nil
	}
	s := p.Adhoc.Source
	return OutsideDecisionSourceFromAdhoc(s), nil
}

// OutsideDecisionAuthoritySourceForPlacement checks the worker branch against
// the negotiated attachment and the exact accepted admission.
func OutsideDecisionAuthoritySourceForPlacement(p OutsideDecisionAuthority, expected PlacementProviderContractResult, accepted PlacementTerminalReceiptParams) (OutsideDecisionSource, error) {
	if !validPlacementContract(expected, expected.Placement) || !expected.OutsideDecision || !validPlacementReceiptIdentity(accepted) ||
		p.Kind != "worker" || p.Worker == nil || p.Adhoc != nil || !validOutsideWorkerForPlacement(*p.Worker, expected.Placement) {
		return OutsideDecisionSource{}, LifecycleInvalid("outside_decision_authority")
	}
	worker := p.Worker
	admission := worker.Source.Admission
	if accepted.DedupNamespaceID != expected.DedupNamespaceID || accepted.RunAdmission.Placement != expected.Placement ||
		admission.ProviderNamespace != accepted.DedupNamespaceID || admission.RunID != accepted.RunAdmission.RunID ||
		worker.Run.ProviderAdmissionKey != accepted.AdmissionKey || admission.ProviderAdmissionKey != accepted.AdmissionKey ||
		!worker.Run.DispatchedAt.Equal(accepted.RunAdmission.DispatchedAt) || worker.Run.PredecessorRunID != accepted.RunAdmission.PredecessorRunID {
		return OutsideDecisionSource{}, LifecycleInvalid("outside_decision_authority")
	}
	return OutsideDecisionSourceFromWorker(worker.Source), nil
}

func OutsideDecisionSourceDigest(source OutsideDecisionSource) (string, error) {
	if !validOutsideSource(source) {
		return "", LifecycleInvalid("outside_decision_source")
	}
	raw, err := json.Marshal(source)
	if err != nil {
		return "", err
	}
	return DispatchRequestDigest(raw)
}
func OutsideDecisionEventDigest(event executor.RunEvent) (string, error) {
	if err := event.Validate(); err != nil {
		return "", LifecycleInvalid("outside_decision_event")
	}
	raw, err := json.Marshal(event)
	if err != nil {
		return "", err
	}
	return DispatchRequestDigest(raw)
}
func OutsideDecisionPublicationDigest(source OutsideDecisionSource, outcome, event string, payload json.RawMessage) (string, error) {
	if !validOutsideSource(source) || !ValidLifecycleID(outcome) || !ValidLifecycleID(event) || !outsideObject(payload) {
		return "", LifecycleInvalid("outside_decision_publication")
	}
	raw, err := json.Marshal(struct {
		Version         int                   `json:"version"`
		Source          OutsideDecisionSource `json:"source"`
		OutcomeID       string                `json:"outcome_id"`
		SelectedEventID string                `json:"selected_event_id"`
		Payload         json.RawMessage       `json:"payload"`
	}{1, source, outcome, event, payload})
	if err != nil {
		return "", err
	}
	return DispatchRequestDigest(raw)
}
