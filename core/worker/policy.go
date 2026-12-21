package worker

import "wefthq.dev/weft/core/gate"

// RetryPolicyProvider is the seam between the neutral workflow runner and
// the active plugin's human-decision escalation policy.
//
// `core/gate.Violation` carries only the generic fields (Type, Description,
// Severity). Domain workflow policy that decides whether a violation should
// be auto-fixed by the engine, escalated for human judgment, or trigger an
// explicit prompt is owned by the active plugin and surfaced through this
// interface.
//
// Plugins implement this interface and register an instance via
// `WorkflowRunner.SetRetryPolicyProvider`. Core never inspects the
// human-decision policy fields directly; it asks the provider.
//
// Per-violation policy travels alongside the violation slice via
// `gate.RunResult.Annotations` (an opaque parallel slice of `any`).
// Implementations type-assert the annotation to recover their own
// policy DTO. Annotations are in-process only (`json:"-"`); transports
// reconstruct them from their own wire payloads.
//
// When no provider is registered, `defaultRetryPolicyProvider` is used.
// The default is intentionally trivial: every violation is auto-fix,
// no escalation is requested, no custom prompt is supplied. This
// preserves the "core owns no domain" rule.
type RetryPolicyProvider interface {
	// Partition splits violations into auto-fixable vs needs-escalation
	// groups based on plugin-defined policy. Returns both the violation
	// slices and parallel annotations slices so the caller can continue
	// to read per-violation policy on the partitioned subsets. The
	// input annotations slice is aligned-by-index with violations; a
	// nil or length-mismatched slice means "no policy attached" and
	// the implementation must degrade gracefully.
	Partition(gateName string, violations []gate.Violation, annotations []any) (autoFix []gate.Violation, autoFixAnnotations []any, escalate []gate.Violation, escalateAnnotations []any)

	// EscalationPrompt returns the human-facing question and options
	// for the given violations. Returns ("", nil) to let the caller
	// use executor.GateReviewPrompt defaults. The annotations slice is
	// aligned-by-index with violations.
	EscalationPrompt(gateName string, violations []gate.Violation, annotations []any, fallback string) (question string, options []string)

	// ShouldEscalate returns true if any violation requires human
	// review. Equivalent to len(escalate) > 0 from Partition.
	ShouldEscalate(violations []gate.Violation, annotations []any) bool

	// ClassifyForRetry annotates each violation with a short action
	// label used in retry-prompt rendering ("AUTO_FIX",
	// "HUMAN_DECISION", "ESCALATE", or empty for no classification).
	// Returns a parallel slice; index i corresponds to violations[i].
	ClassifyForRetry(violations []gate.Violation, annotations []any) []string
}

// defaultRetryPolicyProvider is the trivially permissive provider used
// when no plugin registers one. It treats every violation as auto-fix,
// never escalates, and never supplies a custom prompt. This is the
// "core has no domain" baseline behavior.
type defaultRetryPolicyProvider struct{}

// DefaultRetryPolicyProvider returns the trivial built-in provider.
// Exposed for tests and for callers that want to be explicit about
// using the no-op default rather than relying on nil.
func DefaultRetryPolicyProvider() RetryPolicyProvider {
	return defaultRetryPolicyProvider{}
}

func (defaultRetryPolicyProvider) Partition(_ string, violations []gate.Violation, annotations []any) ([]gate.Violation, []any, []gate.Violation, []any) {
	if len(violations) == 0 {
		return nil, nil, nil, nil
	}
	autoFix := make([]gate.Violation, len(violations))
	copy(autoFix, violations)
	var autoAnn []any
	if len(annotations) == len(violations) {
		autoAnn = make([]any, len(violations))
		copy(autoAnn, annotations)
	}
	return autoFix, autoAnn, nil, nil
}

func (defaultRetryPolicyProvider) EscalationPrompt(_ string, _ []gate.Violation, _ []any, _ string) (string, []string) {
	return "", nil
}

func (defaultRetryPolicyProvider) ShouldEscalate(_ []gate.Violation, _ []any) bool {
	return false
}

func (defaultRetryPolicyProvider) ClassifyForRetry(violations []gate.Violation, _ []any) []string {
	if len(violations) == 0 {
		return nil
	}
	return make([]string, len(violations)) // all empty strings
}
