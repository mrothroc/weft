package executor

import (
	"context"

	"wefthq.dev/weft/core/gate"
)

// UnavailableDisposition separates an unevaluated outcome from its policy action.
type UnavailableDisposition struct {
	Class        gate.UnavailabilityClass
	Reason       string
	PolicyAction string
}

// ResolveUnavailableDisposition uses the shared eligibility, inventory and policy
// contracts. Ineligible errors must be handled as ordinary failures by callers.
func ResolveUnavailableDisposition(ctx context.Context, cause error, policy string) (UnavailableDisposition, bool, error) {
	class, reason := gate.ClassifyUnavailability(ctx, cause, nil)
	if reason == "" {
		return UnavailableDisposition{}, false, nil
	}
	action, err := gate.ResolveUnavailablePolicy(policy, class)
	return UnavailableDisposition{Class: class, Reason: reason, PolicyAction: action}, true, err
}

// MarkUnavailable records what happened independently of permission to continue.
func (r *GateEvaluationRecord) MarkUnavailable(d UnavailableDisposition, cause error) {
	r.GateReason = ""
	r.Outcome = GateEvaluationOutcomeUnavailable
	r.EvaluatedPass = nil
	r.PolicyAction = d.PolicyAction
	r.UnavailableReason = d.Reason
	r.UnavailabilityClass = d.Class
	// An evaluation that returned no result has no serving plugin; never guess.
	r.Provider = ""
	if cause != nil {
		r.Diagnostic = cause.Error()
	}
	r.Passed = false
}
