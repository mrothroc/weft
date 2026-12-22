package gate

// RunResult captures the aggregated outcome of executing gates against a
// single stage output.
type RunResult struct {
	// Accepted is true when every gate passed or was not applicable.
	Accepted bool

	// Reason comes from the first rejecting result, or the first result if all allow advancement.
	Reason string `json:"reason,omitempty"`

	// Diagnostic is an optional, bounded, provider-sanitized explanation of a rejection.
	Diagnostic string `json:"diagnostic,omitempty"`

	// Results holds the per-gate results in execution order.
	Results []GateResult

	// Violations aggregates all violations from every gate result.
	Violations []Violation

	// Annotations is an opaque parallel slice aligned-by-index with
	// Violations. Plugins use this to attach domain-shaped policy
	// (workflow routing, human-decision prompts, severity overrides, etc.)
	// to a violation without polluting the neutral Violation type.
	// Core forwards entries verbatim and never inspects them.
	//
	// Length, when non-nil, must equal len(Violations). Consumers
	// that read annotations must defensively handle nil entries and
	// length mismatches by falling back to "no annotation".
	//
	// `json:"-"` because Annotations carry in-process pointers that do
	// not survive transport hops. Wire formats reconstruct them on the
	// receiving side from their own typed payloads.
	Annotations []any `json:"-"`

	// GateFamilyName identifies the gate set named by the caller.
	GateFamilyName string

	// Stage identifies the pipeline stage that produced the output.
	Stage string
}

// Merge folds a single per-gate result into the aggregate. It appends gr
// to Results, selects Reason, clears Accepted when gr failed, appends gr.Violations, and
// maintains the Annotations length invariant documented on
// RunResult.Annotations:
//
//   - len(gr.Annotations) == len(gr.Violations) (including both zero):
//     annotations are appended verbatim.
//   - mismatched lengths with len(gr.Violations) > 0: len(gr.Violations)
//     nil entries are appended instead (defensive padding so one malformed
//     gate cannot misalign annotations contributed by later gates).
//   - mismatched lengths with no violations: annotations are dropped
//     (there is nothing to align them to).
//
// Core transition and workflow evaluation aggregate exclusively through
// Merge so their semantics cannot drift.
func (r *RunResult) Merge(gr GateResult) {
	if len(r.Results) == 0 || (r.Accepted && !gr.PermitsAdvance()) {
		r.Reason = gr.Reason
		r.Diagnostic = ""
		if !gr.PermitsAdvance() {
			r.Diagnostic = gr.Diagnostic
		}
	}
	r.Results = append(r.Results, gr)
	if !gr.PermitsAdvance() {
		r.Accepted = false
	}
	r.Violations = append(r.Violations, gr.Violations...)
	if len(gr.Annotations) == len(gr.Violations) {
		r.Annotations = append(r.Annotations, gr.Annotations...)
	} else if len(gr.Violations) > 0 {
		r.Annotations = append(r.Annotations, make([]any, len(gr.Violations))...)
	}
}

// AllNotApplicable reports whether at least one gate was evaluated and every
// result is an explicit applicability decision.
func (r RunResult) AllNotApplicable() bool {
	if len(r.Results) == 0 {
		return false
	}
	for _, gr := range r.Results {
		if !gr.IsNotApplicable() {
			return false
		}
	}
	return true
}

// HasEvaluatedPass requires an accepted aggregate with a concrete evaluated pass.
func (r RunResult) HasEvaluatedPass() bool {
	if r.Accepted {
		for _, result := range r.Results {
			if result.IsEvaluatedPass() {
				return true
			}
		}
	}
	return false
}

// NotApplicableGateNames returns the names with an explicit applicability decision.
func (r RunResult) NotApplicableGateNames() []string {
	var names []string
	for _, gr := range r.Results {
		if gr.IsNotApplicable() {
			names = append(names, gr.GateName)
		}
	}
	return names
}
