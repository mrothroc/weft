package process

import "slices"

// ExecutorProfile mirrors executor.ExecutorProfile without importing it.
// Only the fields needed for escalation resolution are included.
type ExecutorProfile struct {
	Name      string
	Strengths []string
}

// ExecutorLister returns available executors with their profiles.
// Defined here to avoid import cycles with internal/executor.
type ExecutorLister interface {
	ListExecutorProfiles() []ExecutorProfile
}

// EscalationDecision is the result of evaluating escalation policies.
// When Triggered is false, TargetEngine is empty and the caller should
// not escalate.
type EscalationDecision struct {
	Triggered    bool   // whether escalation should happen
	TargetEngine string // the engine to dispatch to (empty if not triggered)
	Message      string // hint text from the policy
}

// ResolveEscalation evaluates escalation policies against the current gate failure context.
// It finds policies matching gateName where attemptCount >= policy.AfterAttempts,
// then applies the policy's strategy to select a target engine from the available executors.
//
// Policies are evaluated in slice order (i.e., YAML declaration order). The first
// policy that matches both the gate name and attempt threshold, and for which a
// suitable engine exists, wins. This means earlier policies in the YAML file take
// precedence over later ones.
//
// Strategies:
//   - different_engine: any engine that is not currentEngine (inert with single executor)
//   - matching_strength: engine whose Strengths contains policy.Need AND is not currentEngine (inert with single executor)
//   - verification: engine whose Strengths contains policy.Need (CAN be same engine —
//     intentionally NOT inert, because verification requests a second opinion which may
//     use the same engine with a fresh context)
//
// Returns the first matching decision, or an empty (non-triggered) decision if no match.
// If lister is nil, returns an empty decision (inert — safe for environments without executors).
func ResolveEscalation(
	policies []EscalationPolicy,
	gateName string,
	attemptCount int,
	currentEngine string,
	lister ExecutorLister,
) EscalationDecision {
	if lister == nil {
		return EscalationDecision{}
	}

	// Fetch profiles once outside the policy loop to avoid redundant calls.
	profiles := lister.ListExecutorProfiles()

	for _, policy := range policies {
		if policy.Gate != gateName {
			continue
		}
		if attemptCount < policy.AfterAttempts {
			continue
		}

		if target, ok := applyStrategy(policy, currentEngine, profiles); ok {
			return EscalationDecision{
				Triggered:    true,
				TargetEngine: target,
				Message:      policy.Message,
			}
		}
	}

	return EscalationDecision{}
}

// applyStrategy selects a target engine from profiles based on the policy strategy.
// Returns the engine name and true if a match is found, or ("", false) otherwise.
func applyStrategy(policy EscalationPolicy, currentEngine string, profiles []ExecutorProfile) (string, bool) {
	switch policy.Strategy {
	case "different_engine":
		for _, p := range profiles {
			if p.Name != currentEngine {
				return p.Name, true
			}
		}
	case "matching_strength":
		for _, p := range profiles {
			if p.Name != currentEngine && slices.Contains(p.Strengths, policy.Need) {
				return p.Name, true
			}
		}
	case "verification":
		for _, p := range profiles {
			if slices.Contains(p.Strengths, policy.Need) {
				return p.Name, true
			}
		}
	}
	return "", false
}
