package daemonproto

import (
	"encoding/json"
	"reflect"

	coreplugin "wefthq.dev/weft/core/plugin"
)

// MethodDispatchRefusalRead is optional. The provider consults retained
// admission and grant authority without opening a handle or attempting enqueue.
const MethodDispatchRefusalRead = "dispatch_refusal_read_v1"

type DispatchRefusalReadParams struct {
	Version              int                       `json:"version"`
	Placement            string                    `json:"placement"`
	Namespace            string                    `json:"namespace"`
	ProviderAdmissionKey string                    `json:"provider_admission_key"`
	RunID                string                    `json:"run_id"`
	RequestDigest        string                    `json:"request_digest"`
	Binding              *DispatchLifecycleBinding `json:"binding,omitempty"`
	AcceptanceEffectID   string                    `json:"acceptance_effect_id,omitempty"`
}

// FinalForOccurrence certifies that no delivery of this request has been
// accepted or can subsequently acquire admission, session or lease authority.
type DispatchRefusalReadResult struct {
	Identity           DispatchRefusalReadParams `json:"identity"`
	Decision           string                    `json:"decision"`
	DecisionDigest     string                    `json:"decision_digest,omitempty"`
	FinalForOccurrence bool                      `json:"final_for_occurrence"`
	Session            string                    `json:"session"`
	Lease              string                    `json:"lease"`
}

func (p DispatchRefusalReadParams) valid() bool {
	if p.Version != 1 || !ValidLifecycleID(p.Namespace) || !ValidLifecycleID(p.ProviderAdmissionKey) || !ValidLifecycleID(p.RunID) || !ValidLifecycleDigest(p.RequestDigest) {
		return false
	}
	if p.Placement == "pool" {
		b := p.Binding
		return b != nil && ValidLifecycleBinding(*b) && b.RunID == p.RunID && b.ProviderAdmissionKey == p.ProviderAdmissionKey && ValidLifecycleID(p.AcceptanceEffectID)
	}
	return coreplugin.ValidPlacementName(p.Placement) && p.Binding == nil && p.AcceptanceEffectID == ""
}

func DecodeDispatchRefusalReadParams(raw json.RawMessage) (DispatchRefusalReadParams, error) {
	return DecodeLifecycle[DispatchRefusalReadParams](raw, func(value any) (bool, bool) {
		return value.(DispatchRefusalReadParams).valid(), true
	})
}

func DecodeDispatchRefusalReadResult(raw json.RawMessage, expected DispatchRefusalReadParams) (DispatchRefusalReadResult, error) {
	r, err := DecodeLifecycle[DispatchRefusalReadResult](raw, func(value any) (bool, bool) {
		return reflect.DeepEqual(value.(DispatchRefusalReadResult).Identity, expected) && expected.valid(), true
	})
	activeState := func(v string) bool { return v == "inactive" || v == "active" || v == "unknown" }
	if err != nil || !activeState(r.Session) || !activeState(r.Lease) {
		return DispatchRefusalReadResult{}, LifecycleInvalid("refusal_read")
	}
	switch r.Decision {
	case "refused":
		if !ValidLifecycleDigest(r.DecisionDigest) {
			return DispatchRefusalReadResult{}, LifecycleInvalid("refusal_digest")
		}
	case "accepted", "unknown":
		if r.FinalForOccurrence || r.DecisionDigest != "" {
			return DispatchRefusalReadResult{}, LifecycleInvalid("refusal_decision")
		}
	default:
		return DispatchRefusalReadResult{}, LifecycleInvalid("refusal_decision")
	}
	return r, nil
}
