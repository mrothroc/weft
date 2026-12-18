// Package gate defines the core abstractions for quality-gate pipelines.
//
// A gate is a single verification check that inspects a stage output and
// produces a result. Gates are organized into families, where each family
// declares a set of related gates for a particular pipeline stage.
//
// These interfaces are domain-agnostic: they model the gate analysis pattern
// without reference to any specific domain (software delivery, medical imaging, etc.).
// Domain-specific gate implementations satisfy these interfaces.
package gate

import (
	"context"
	"encoding/json"

	coreresult "wefthq.dev/weft/core/result"
)

// GateType classifies a gate's evaluation behavior.
type GateType string

const (
	// Deterministic gates produce identical results for identical inputs.
	// They have no randomness or external dependencies that could vary.
	Deterministic GateType = "deterministic"

	// Stochastic gates may produce different results for identical inputs,
	// typically because they involve AI/ML models or external services.
	Stochastic GateType = "stochastic"
)

// StageOutput wraps the output of a pipeline stage for gate evaluation.
// The gate does not know or prescribe what the output contains; it is
// an opaque carrier whose concrete type is known only to the gate
// implementation that inspects it.
type StageOutput struct {
	// Stage identifies which pipeline stage produced this output.
	Stage string

	// Data holds the stage's output payload. Gate implementations
	// type-assert this to their expected concrete type.
	Data any

	// Artifacts lists file paths produced by the stage (e.g., generated
	// code, reports). Engines populate this; it flows through to RunResult.
	Artifacts []string
}

// Violation captures a single typed quality violation found by a gate.
//
// It is an alias for the canonical neutral type core/result.Violation —
// one declaration, one JSON wire shape ({"type","description","severity"},
// lowercase). Anywhere a Violation is marshaled (e.g. persisted gate
// checkpoints) the canonical lowercase keys are produced; legacy payloads
// written before the alias used TitleCase field names and remain readable
// via encoding/json's case-insensitive field matching.
//
// The four human-decision workflow-policy fields that historically lived here
// (ActionClass, RequestEscalation, Question, Options) were moved out
// in an earlier refactor — they are domain-shaped concerns, not gate-evaluation
// concerns. Plugins that need to attach workflow policy to a violation
// do so via the opaque `gate.RunResult.Annotations` slice, which is
// aligned-by-index with `RunResult.Violations`. Plugins define and serialize
// their own policy annotations at their own boundary.
//
// Severity stays on the neutral type because it is a generic enum
// (CRITICAL/HIGH/MEDIUM/LOW/INFO) used by validators, linters,
// compliance gates, and ML pipelines — not just software-delivery review.
type Violation = coreresult.Violation

// GateResult captures the outcome of a single gate check.
type GateResult struct {
	// Passed is true when the gate's criteria are satisfied.
	Passed bool

	// NotApplicable permits the caller to continue without recording a pass.
	NotApplicable bool `json:"not_applicable,omitempty"`

	// EvaluationSkipped preserves an approval's advancement without pass evidence.
	EvaluationSkipped bool `json:"evaluation_skipped,omitempty"`
	NoChangeValidated bool `json:"no_change_validated,omitempty"`

	// GateName identifies which gate produced this result.
	GateName string

	// Provider is the plugin id that served this gate evaluation: the owner of
	// the routed component for a plugin gate, or the bundled plugin that
	// registered a local gate. It is neutral serving identity, not a model
	// provider, and is empty when no serving plugin is known (an unavailable or
	// errored evaluation with no returned result).
	Provider string `json:"provider,omitempty"`

	// Evidence is an opaque provider payload from an evaluated pass.
	Evidence json.RawMessage `json:"evidence,omitempty"`

	// DisputeAcknowledgements carries the provider's correlated dispositions
	// for gate finding disputes submitted with this evaluation.
	DisputeAcknowledgements []coreresult.DisputeAcknowledgement `json:"dispute_acknowledgements,omitempty"`

	// Reason is the gate’s optional explanation of its verdict.
	Reason string `json:"reason,omitempty"`

	// Violations lists the typed violations found during the check.
	// An empty slice with Passed == true means no violations.
	Violations []Violation

	// Annotations is an opaque parallel slice aligned-by-index with
	// Violations. Plugins use this to attach domain-shaped policy
	// (workflow routing, human-decision prompts, severity overrides, etc.) to
	// a violation without polluting the neutral Violation type. Core
	// forwards entries verbatim and never inspects them.
	//
	// Length, when non-nil, must equal len(Violations). Consumers
	// that read annotations must defensively handle nil entries and
	// length mismatches by falling back to "no annotation".
	//
	// `json:"-"` because annotations carry in-process pointers that
	// do not survive transport hops; wire formats reconstruct them
	// on the receiving side from their own typed payloads.
	Annotations []any `json:"-"`

	// EliminationSet indicates whether this gate's failure should
	// place the artifact into the elimination set, meaning no
	// further processing is warranted.
	EliminationSet bool
}

// IsNotApplicable reports a valid determination that no criteria apply.
func (r GateResult) IsNotApplicable() bool {
	return r.NotApplicable && coreresult.ValidNotApplicable(r.Passed, r.Reason, r.Violations) && len(r.Annotations) == 0
}

// PermitsAdvance reports whether this result allows the caller to continue.
func (r GateResult) PermitsAdvance() bool {
	if r.NotApplicable {
		return r.IsNotApplicable()
	}
	return r.Passed
}

// IsEvaluatedPass reports a positive verdict backed by an applicable evaluation.
func (r GateResult) IsEvaluatedPass() bool {
	return r.Passed && !r.NotApplicable && !r.EvaluationSkipped
}

// Gate defines a single verification check within a gate family.
type Gate interface {
	// Name returns a human-readable identifier for this gate.
	Name() string

	// Type returns whether this gate is deterministic or stochastic.
	Type() GateType

	// Check evaluates the stage output and returns a result.
	// A non-nil error indicates the gate itself failed to execute
	// (e.g., network failure), not that the artifact has violations.
	Check(ctx context.Context, output StageOutput) (GateResult, error)
}

// GateFamily declares a cohesive set of gates for a pipeline stage.
// Families group related verification checks that collectively assess
// one aspect of quality for a given stage.
type GateFamily interface {
	// Name returns a human-readable identifier for this family.
	Name() string

	// Stage returns the pipeline stage this family applies to
	// (e.g., "design", "build", "deploy"). Stage names are
	// defined by the pipeline, not by this package.
	Stage() string

	// Gates returns the ordered set of gates in this family.
	Gates() []Gate
}
