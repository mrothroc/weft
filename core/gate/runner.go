package gate

import (
	"context"
	"fmt"
)

// RunResult captures the aggregated outcome of executing all gates in a
// family against a single stage output.
type RunResult struct {
	// Accepted is true when every gate passed or was not applicable.
	Accepted bool

	// Reason comes from the first rejecting result, or the first result if all allow advancement.
	Reason string `json:"reason,omitempty"`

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

	// GateFamilyName identifies which gate family was evaluated.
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
// Both GateRunner.Run and core/transition.Run aggregate exclusively
// through Merge so their semantics cannot drift.
func (r *RunResult) Merge(gr GateResult) {
	if len(r.Results) == 0 || (r.Accepted && !gr.PermitsAdvance()) {
		r.Reason = gr.Reason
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

// GateRunner orchestrates the execution of a gate family against stage
// output, collects results, computes an accept/reject decision, and
// optionally feeds results to a MetricsCollector.
type GateRunner struct {
	metrics *MetricsCollector
}

// NewGateRunner creates a runner. The metrics collector is optional;
// pass nil to skip metrics recording.
func NewGateRunner(metrics *MetricsCollector) *GateRunner {
	return &GateRunner{metrics: metrics}
}

// Run executes every gate in the family against the given stage output.
// It respects context cancellation between gate executions.
//
// A non-nil error is returned only when gate execution itself fails
// (e.g., a gate returns an error or the context is cancelled). Violations
// found by gates are not errors -- they are captured in RunResult.
// Per-gate annotations are aggregated using the length-parity semantics
// documented on RunResult.Merge.
func (r *GateRunner) Run(ctx context.Context, family GateFamily, output StageOutput) (*RunResult, error) {
	gates := family.Gates()

	result := &RunResult{
		Accepted:       true,
		Results:        make([]GateResult, 0, len(gates)),
		Violations:     nil,
		GateFamilyName: family.Name(),
		Stage:          family.Stage(),
	}

	for _, g := range gates {
		// Check for context cancellation before executing each gate.
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("gate runner: context cancelled before gate %q: %w", g.Name(), err)
		}

		gr, err := g.Check(ctx, output)
		if err != nil {
			return nil, fmt.Errorf("gate runner: gate %q failed: %w", g.Name(), err)
		}

		result.Merge(gr)
	}

	// Feed results to metrics collector if one was provided.
	if r.metrics != nil {
		r.metrics.Record(result.Results)
	}

	return result, nil
}
