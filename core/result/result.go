package result

import (
	"encoding/json"
	"strings"
)

// Result is the domain-neutral outcome of a single gate evaluation.
// Any plugin's gate can produce a Result; core code may inspect Passed,
// GateName, Reason, and Violations for orchestration but must treat
// Details as opaque.
type Result struct {
	// Passed is true when the gate's criteria are satisfied.
	Passed bool `json:"passed"`

	// NotApplicable records an evaluation with no applicable criteria.
	NotApplicable bool `json:"not_applicable,omitempty"`

	// EvaluationSkipped marks an approval granted without an evaluation.
	EvaluationSkipped bool `json:"evaluation_skipped,omitempty"`
	NoChangeValidated bool `json:"no_change_validated,omitempty"`

	// GateName identifies which gate produced this result. The
	// vocabulary of names is owned by the plugin, not by core.
	GateName string `json:"gate_name"`

	// Reason is a human-readable explanation of why the gate passed
	// or failed. Optional; intended for logs and operator-facing
	// surfaces.
	Reason string `json:"reason,omitempty"`

	// Violations lists the typed violations the gate observed.
	// Empty when Passed is true; may be empty when Passed is false
	// (e.g., a system-level gate failure with only Reason set).
	Violations []Violation `json:"violations,omitempty"`

	// Details is a plugin-defined payload preserved verbatim by
	// core. Plugins serialize their own DTO (scoring, disposition,
	// usage telemetry, etc.) into Details and provide typed
	// accessors in their own packages. Core never unmarshals
	// Details — it is opaque by design.
	Details json.RawMessage `json:"details,omitempty"`

	// Evidence is an opaque provider payload from an evaluated pass.
	Evidence json.RawMessage `json:"evidence,omitempty"`

	// ViolationAnnotations carries opaque policy objects aligned with Violations.
	ViolationAnnotations []map[string]any `json:"violation_annotations,omitempty"`
}

// ValidNotApplicable checks the invariant for a result claiming no applicable criteria.
func ValidNotApplicable(passed bool, reason string, violations []Violation) bool {
	return !passed && strings.TrimSpace(reason) != "" && len(violations) == 0
}

// Violation is a single typed observation produced by a gate. The
// vocabulary of Type values is owned by the gate family producing
// them; core does not enumerate them.
type Violation struct {
	// Type classifies the violation using the producing family's
	// guarantee-type alphabet (e.g., "completeness", "consistency",
	// "correctness"). Plugins define and document their own
	// vocabulary.
	Type string `json:"type"`

	// Description is a human-readable explanation of what was
	// violated. Required.
	Description string `json:"description"`

	// Severity indicates the impact level. The standard alphabet is
	// CRITICAL / HIGH / MEDIUM / LOW / INFO. The vocabulary is
	// generic across domains (review, lint, compliance, ML
	// pipelines all use the same scale), so it lives on the
	// neutral type rather than in Details.
	Severity string `json:"severity"`
}
