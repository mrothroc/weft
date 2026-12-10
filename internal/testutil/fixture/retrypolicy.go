package fixture

import (
	"strings"

	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
)

// RetryDirective is the neutral per-violation policy annotation used by
// fixture gate runners. It plays the role a plugin-owned policy DTO plays in
// production: gates attach one entry per violation via
// gate.RunResult.Annotations (an opaque parallel []any), and the registered
// RetryPolicy reads them back to decide auto-fix vs human escalation.
type RetryDirective struct {
	// Escalate routes the violation to the human-escalation bucket instead
	// of the auto-fix revision loop.
	Escalate bool

	// RetryLabel is the short action label surfaced by ClassifyForRetry for
	// retry-prompt rendering. Empty means "no classification".
	RetryLabel string

	// Question is the human-facing prompt to surface when escalating. Empty
	// lets the runner fall back to the caller-supplied default.
	Question string

	// Options suggests concrete responses the human can choose from.
	Options []string
}

// RetryPolicy is a neutral core/worker.RetryPolicyProvider test double. It
// reads RetryDirective annotations attached parallel to violations and
// implements the same seam semantics a plugin provider implements: partition
// by directive, escalate when any directive demands it, surface the first
// escalating directive's question/options, and label violations for retry
// prompts. Nil, short, or foreign-typed annotation entries degrade to the
// zero directive (auto-fix, no label), matching the seam's documented
// degrade-gracefully contract.
type RetryPolicy struct{}

// NewRetryPolicy returns a neutral retry-policy provider for tests.
func NewRetryPolicy() *RetryPolicy {
	return &RetryPolicy{}
}

var _ coreworker.RetryPolicyProvider = (*RetryPolicy)(nil)

// DirectiveAt returns the RetryDirective at index i within annotations, or
// the zero value when no directive is present at that index.
func DirectiveAt(annotations []any, i int) RetryDirective {
	if i < 0 || i >= len(annotations) || annotations[i] == nil {
		return RetryDirective{}
	}
	if d, ok := annotations[i].(RetryDirective); ok {
		return d
	}
	if dp, ok := annotations[i].(*RetryDirective); ok && dp != nil {
		return *dp
	}
	return RetryDirective{}
}

// Partition implements coreworker.RetryPolicyProvider.
func (p *RetryPolicy) Partition(_ string, violations []gate.Violation, annotations []any) (autoFix []gate.Violation, autoFixAnnotations []any, escalate []gate.Violation, escalateAnnotations []any) {
	haveAnn := len(annotations) == len(violations)
	for i, v := range violations {
		var ann any
		if haveAnn {
			ann = annotations[i]
		}
		if DirectiveAt(annotations, i).Escalate {
			escalate = append(escalate, v)
			escalateAnnotations = append(escalateAnnotations, ann)
			continue
		}
		autoFix = append(autoFix, v)
		autoFixAnnotations = append(autoFixAnnotations, ann)
	}
	return autoFix, autoFixAnnotations, escalate, escalateAnnotations
}

// EscalationPrompt implements coreworker.RetryPolicyProvider. It returns the
// first escalating directive's question/options, falling back to the
// caller-supplied default question and a small canned options list so the
// runner always has something to surface.
func (p *RetryPolicy) EscalationPrompt(_ string, violations []gate.Violation, annotations []any, fallback string) (string, []string) {
	for i := range violations {
		d := DirectiveAt(annotations, i)
		if !d.Escalate {
			continue
		}
		question := strings.TrimSpace(d.Question)
		if question == "" {
			question = fallback
		}
		options := append([]string{}, d.Options...)
		if len(options) == 0 {
			options = defaultRetryEscalationOptions()
		}
		return question, options
	}
	return fallback, defaultRetryEscalationOptions()
}

// ShouldEscalate implements coreworker.RetryPolicyProvider.
func (p *RetryPolicy) ShouldEscalate(violations []gate.Violation, annotations []any) bool {
	for i := range violations {
		if DirectiveAt(annotations, i).Escalate {
			return true
		}
	}
	return false
}

// ClassifyForRetry implements coreworker.RetryPolicyProvider.
func (p *RetryPolicy) ClassifyForRetry(violations []gate.Violation, annotations []any) []string {
	if len(violations) == 0 {
		return nil
	}
	out := make([]string, len(violations))
	for i := range violations {
		out[i] = DirectiveAt(annotations, i).RetryLabel
	}
	return out
}

// defaultRetryEscalationOptions is the canned options list used when an
// escalating directive does not supply its own.
func defaultRetryEscalationOptions() []string {
	return []string{
		"Provide the preferred approach and resume",
		"Request another revision with specific guidance",
		"Cancel or re-scope the work item",
	}
}
