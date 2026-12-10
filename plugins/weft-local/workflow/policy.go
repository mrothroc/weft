// Package workflow owns the SDLC HITL (human-in-the-loop) workflow
// policy that an earlier cleanup moved out of `core/gate.Violation`.
//
// `core/gate.Violation` carries only the neutral fields (Type, Description,
// Severity). The four SDLC-shaped fields that previously lived there
// (ActionClass, RequestEscalation, Question, Options) now live here in
// `ViolationPolicy` and travel alongside the violation slice via
// `gate.RunResult.Annotations`.
//
// The `Provider` type implements `core/worker.RetryPolicyProvider` and
// is registered with `WorkflowRunner.SetRetryPolicyProvider` during the
// SDLC plugin's bootstrap. Core never inspects the four HITL fields
// directly; it asks the provider.
package workflow

import (
	"fmt"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
)

// Action labels recognized by the SDLC retry/escalation pipeline.
const (
	// ActionAutoFix means the engine can address the violation autonomously
	// in a revision loop.
	ActionAutoFix = "AUTO_FIX"

	// ActionHumanDecision means the violation requires human judgment;
	// route to the human review pipeline.
	ActionHumanDecision = "HUMAN_DECISION"

	// ActionEscalate means the KB has already been consulted with no
	// match; route directly to escalation.
	ActionEscalate = "ESCALATE"

	// ActionMustFix is a stochastic-AC verifier label retained for
	// back-compat; treated equivalently to AUTO_FIX by the partitioner
	// (the engine will revise; no human routing required).
	ActionMustFix = "MUST_FIX"
)

// ViolationPolicy is the SDLC-shaped per-violation policy attached
// alongside `gate.Violation` via `gate.RunResult.Annotations`. It
// contains exactly the four fields that used to live on Violation
// before they were extracted here.
//
// The JSON tags match the neutral carrier keys that `policyFromMap`
// decodes (action_class/request_escalation/question/options). This makes
// the in-process DTO and the wire-serialized form one and the same: when
// the retry-classification protocol (daemon.retry_classify /
// daemon.retry_prompt) marshals an annotation to JSON and the
// receiving plugin decodes it back to a map, `PolicyAt`'s map-shape branch
// reconstructs the identical ViolationPolicy. Without these tags the
// default PascalCase encoding (`ActionClass`) would not round-trip through
// the snake_case carrier and every violation would silently degrade to the
// zero (auto-fix) policy.
type ViolationPolicy struct {
	// ActionClass classifies how the violation should be handled:
	//   - AUTO_FIX (or MUST_FIX or empty): engine fixes via revision loop.
	//   - HUMAN_DECISION: requires human judgment.
	//   - ESCALATE: KB already consulted; route to escalation.
	ActionClass string `json:"action_class,omitempty"`

	// RequestEscalation indicates the gate is explicitly demanding
	// the revision loop stops and the task routes to a human.
	RequestEscalation bool `json:"request_escalation,omitempty"`

	// Question is the human-facing prompt to surface when escalation
	// is requested. Empty values let the runner fall back to a
	// gate-name-based default.
	Question string `json:"question,omitempty"`

	// Options suggests concrete responses the human can choose from.
	Options []string `json:"options,omitempty"`
}

// Provider implements `core/worker.RetryPolicyProvider` for the SDLC
// plugin. It looks up `ViolationPolicy` from the parallel annotations
// slice attached to `gate.RunResult.Annotations`.
type Provider struct{}

// NewProvider returns a new SDLC workflow policy provider.
func NewProvider() *Provider {
	return &Provider{}
}

// Compile-time check that Provider implements both the workflow runner
// (core/worker) and the legacy executor runtime (core/executor) policy
// interfaces. The runtime's EscalationClassifier intentionally mirrors
// a subset of RetryPolicyProvider so a single plugin Provider can
// satisfy both seams.
var (
	_ worker.RetryPolicyProvider    = (*Provider)(nil)
	_ executor.EscalationClassifier = (*Provider)(nil)
)

// PolicyAt returns the ViolationPolicy at index i within annotations,
// or the zero value if no annotation is present at that index. It
// safely handles nil/short slices and non-ViolationPolicy entries
// (degrades to zero value rather than panicking).
//
// Recognized annotation shapes (each falls back to the next):
//   - ViolationPolicy / *ViolationPolicy (the canonical typed DTO).
//   - map[string]any with the well-known string keys "action_class",
//     "request_escalation", "question", "options". This shape is the
//     neutral carrier used by internal/process — which is forbidden
//     from importing the SDLC plugin — to thread ActionClass through
//     the gate-contract conversion seam without a plugin dependency.
func PolicyAt(annotations []any, i int) ViolationPolicy {
	if i < 0 || i >= len(annotations) {
		return ViolationPolicy{}
	}
	if annotations[i] == nil {
		return ViolationPolicy{}
	}
	if p, ok := annotations[i].(ViolationPolicy); ok {
		return p
	}
	if pp, ok := annotations[i].(*ViolationPolicy); ok && pp != nil {
		return *pp
	}
	if m, ok := annotations[i].(map[string]any); ok {
		return policyFromMap(m)
	}
	return ViolationPolicy{}
}

// policyFromMap decodes the neutral map shape used by internal/process
// (and other plugin-agnostic adapters) back into a ViolationPolicy.
// Missing or wrong-typed keys decode to their zero value.
func policyFromMap(m map[string]any) ViolationPolicy {
	var p ViolationPolicy
	if v, ok := m["action_class"].(string); ok {
		p.ActionClass = v
	}
	if v, ok := m["request_escalation"].(bool); ok {
		p.RequestEscalation = v
	}
	if v, ok := m["question"].(string); ok {
		p.Question = v
	}
	if v, ok := m["options"].([]string); ok {
		p.Options = append([]string(nil), v...)
	} else if v, ok := m["options"].([]any); ok {
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		if len(out) > 0 {
			p.Options = out
		}
	}
	return p
}

// Partition splits violations into auto-fix vs escalate groups based on
// the ActionClass and RequestEscalation fields of the parallel
// ViolationPolicy annotations. Returns the per-group annotations
// alongside the violations so callers can continue to read policy.
// Implements RetryPolicyProvider.
func (p *Provider) Partition(_ string, violations []gate.Violation, annotations []any) (autoFix []gate.Violation, autoFixAnnotations []any, escalate []gate.Violation, escalateAnnotations []any) {
	haveAnn := len(annotations) == len(violations)
	for i, v := range violations {
		pol := PolicyAt(annotations, i)
		if isEscalatePolicy(pol) {
			escalate = append(escalate, v)
			if haveAnn {
				escalateAnnotations = append(escalateAnnotations, annotations[i])
			} else {
				escalateAnnotations = append(escalateAnnotations, nil)
			}
			continue
		}
		autoFix = append(autoFix, v)
		if haveAnn {
			autoFixAnnotations = append(autoFixAnnotations, annotations[i])
		} else {
			autoFixAnnotations = append(autoFixAnnotations, nil)
		}
	}
	return autoFix, autoFixAnnotations, escalate, escalateAnnotations
}

// PartitionIndices returns the indices into violations for the auto-fix and
// escalate Partition groups, computed in a SINGLE pass over the original slice
// using the same per-index escalation predicate Partition applies. Each source
// index lands in exactly one bucket, in original order.
//
// This is the source-of-truth the daemon.retry_classify wire protocol uses to
// fill auto_fix_indices / escalate_indices. It replaces the prior approach of
// re-deriving indices from the returned subsets via a value-equality scan,
// which produced duplicate-index ambiguity when two value-identical violations
// were split across the two buckets by differing annotations: both scans
// resolved to the same source index, so the host sliced the wrong annotation
// into the escalate bucket and lost the human prompt. Classifying by index
// here is deterministic and unambiguous regardless of value collisions.
func (p *Provider) PartitionIndices(_ string, violations []gate.Violation, annotations []any) (autoFixIndices, escalateIndices []int) {
	for i := range violations {
		if isEscalatePolicy(PolicyAt(annotations, i)) {
			escalateIndices = append(escalateIndices, i)
			continue
		}
		autoFixIndices = append(autoFixIndices, i)
	}
	return autoFixIndices, escalateIndices
}

// EscalationPrompt returns the first non-empty Question/Options pair from
// the violations' policies, falling back to the supplied default and a
// canned options list. Implements RetryPolicyProvider.
func (p *Provider) EscalationPrompt(gateName string, violations []gate.Violation, annotations []any, fallback string) (string, []string) {
	for i, v := range violations {
		pol := PolicyAt(annotations, i)
		if !isEscalatePolicy(pol) {
			continue
		}
		question := strings.TrimSpace(pol.Question)
		if question == "" {
			if strings.TrimSpace(fallback) != "" {
				question = fallback
			} else if gateName != "" {
				question = fmt.Sprintf("Gate %q requested human review: %s", gateName, strings.TrimSpace(v.Description))
			} else {
				question = fmt.Sprintf("Human review requested: %s", strings.TrimSpace(v.Description))
			}
		}
		options := append([]string{}, pol.Options...)
		if len(options) == 0 {
			options = defaultEscalationOptions()
		}
		return question, options
	}
	return fallback, defaultEscalationOptions()
}

// ShouldEscalate returns true if any violation has a policy that
// requests escalation. Implements RetryPolicyProvider.
func (p *Provider) ShouldEscalate(violations []gate.Violation, annotations []any) bool {
	for i := range violations {
		pol := PolicyAt(annotations, i)
		if isEscalatePolicy(pol) {
			return true
		}
	}
	return false
}

// ClassifyForRetry returns the ActionClass label for each violation, or
// an empty string when no policy is attached. Implements
// RetryPolicyProvider. The returned slice is parallel to violations.
func (p *Provider) ClassifyForRetry(violations []gate.Violation, annotations []any) []string {
	if len(violations) == 0 {
		return nil
	}
	out := make([]string, len(violations))
	for i := range violations {
		pol := PolicyAt(annotations, i)
		out[i] = pol.ActionClass
	}
	return out
}

// AttachPolicy appends `policy` to `result.Annotations` so it lines up
// with the violation just appended to `result.Violations`. Use this in
// gate constructors to keep the slices in lockstep.
//
// If `policy` is the zero value, AttachPolicy still appends a nil entry
// so the parallel-slice invariant is preserved for downstream code that
// relies on `len(Annotations) == len(Violations)`.
func AttachPolicy(result *gate.RunResult, policy ViolationPolicy) {
	if result == nil {
		return
	}
	if isZeroPolicy(policy) {
		result.Annotations = append(result.Annotations, nil)
		return
	}
	result.Annotations = append(result.Annotations, policy)
}

// isZeroPolicy reports whether p is the zero value. Used in lieu of
// `p == ViolationPolicy{}` because the embedded []string slice makes
// the struct non-comparable with ==.
func isZeroPolicy(p ViolationPolicy) bool {
	return p.ActionClass == "" && !p.RequestEscalation && p.Question == "" && len(p.Options) == 0
}

// AttachPolicies replaces `result.Annotations` with the provided slice
// after enforcing length parity with `result.Violations`. If the
// supplied slice is shorter, it is padded with nils; if longer, it is
// truncated.
func AttachPolicies(result *gate.RunResult, policies []any) {
	if result == nil {
		return
	}
	want := len(result.Violations)
	if len(policies) == want {
		result.Annotations = policies
		return
	}
	out := make([]any, want)
	for i := 0; i < want && i < len(policies); i++ {
		out[i] = policies[i]
	}
	result.Annotations = out
}

// isEscalatePolicy reports whether the given policy should route the
// violation to the escalation branch.
func isEscalatePolicy(p ViolationPolicy) bool {
	if p.RequestEscalation {
		return true
	}
	switch p.ActionClass {
	case ActionHumanDecision, ActionEscalate:
		return true
	}
	return false
}

// defaultEscalationOptions returns the canned options list used when a
// gate does not supply its own. Kept identical to the original wording so
// downstream tooling sees the same prompts.
func defaultEscalationOptions() []string {
	return []string{
		"Provide the preferred approach and resume",
		"Request another revision with specific guidance",
		"Cancel or re-scope the task",
	}
}
