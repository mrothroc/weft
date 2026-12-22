package result

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
)

// MaxDiagnosticBytes bounds the decoded rejection diagnostic, including any truncation marker.
const MaxDiagnosticBytes = 512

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

	// Diagnostic is an optional, bounded, provider-sanitized explanation of a rejection.
	Diagnostic string `json:"diagnostic,omitempty"`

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

	// DisputeAcknowledgements carries the provider's correlated dispositions
	// for gate finding disputes submitted with this evaluation. Core validates
	// the wire shape; orchestration correlates each acknowledgement with the
	// request, evaluated HEAD, and serving provider.
	DisputeAcknowledgements []DisputeAcknowledgement `json:"dispute_acknowledgements,omitempty"`
}

// DisputeAcknowledgement is one provider disposition of a submitted finding
// dispute. DisputeID is the submitted finding_ref.
type DisputeAcknowledgement struct {
	DisputeID    string `json:"dispute_id"`
	ReviewedHead string `json:"reviewed_head"`
	Resolution   string `json:"resolution"`
	Reason       string `json:"reason"`
}

const (
	// DisputeResolutionUpheld means the provider evaluated the dispute and
	// maintained the finding.
	DisputeResolutionUpheld = "upheld"
	// DisputeResolutionWithdrawn means the provider evaluated the dispute and
	// withdrew the finding.
	DisputeResolutionWithdrawn = "withdrawn"
	// MaxDisputeAcknowledgementReasonBytes bounds provider explanation text.
	MaxDisputeAcknowledgementReasonBytes = 1024
	// MaxDisputeAcknowledgements bounds one result to the dispute request cap.
	MaxDisputeAcknowledgements = 4
)

// ValidateDisputeAcknowledgements refuses malformed or unsupported
// acknowledgement members at both plugin and daemon decoder boundaries.
func ValidateDisputeAcknowledgements(acks []DisputeAcknowledgement) error {
	if len(acks) > MaxDisputeAcknowledgements {
		return fmt.Errorf("dispute_acknowledgements must contain at most %d entries", MaxDisputeAcknowledgements)
	}
	for _, ack := range acks {
		if !disputeAckText(ack.DisputeID, 1024) {
			return fmt.Errorf("dispute_acknowledgements requires a nonblank dispute_id")
		}
		if !disputeAckText(ack.ReviewedHead, 256) {
			return fmt.Errorf("dispute_acknowledgements requires a nonblank reviewed_head")
		}
		switch ack.Resolution {
		case DisputeResolutionUpheld, DisputeResolutionWithdrawn:
		default:
			return fmt.Errorf("dispute_acknowledgements resolution must be %q or %q", DisputeResolutionUpheld, DisputeResolutionWithdrawn)
		}
		if !disputeAckText(ack.Reason, MaxDisputeAcknowledgementReasonBytes) || strings.ContainsRune(ack.Reason, 0) {
			return fmt.Errorf("dispute_acknowledgements requires a nonblank bounded reason")
		}
	}
	return nil
}

func disputeAckText(value string, maxBytes int) bool {
	return len(value) <= maxBytes && strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0)
}

// ValidRejectionDiagnostic checks a supplied diagnostic. Providers own disclosure safety.
func ValidRejectionDiagnostic(s string) bool {
	return len(s) <= MaxDiagnosticBytes && strings.TrimSpace(s) != "" && strings.IndexFunc(s, unicode.IsControl) < 0 && !strings.ContainsAny(s, "\u2028\u2029")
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

	// Remedy is optional advice. It grants no permission to act.
	Remedy *Remedy `json:"remedy,omitempty"`
}

type Authority string

const (
	AuthorityAgent    Authority = "agent"
	AuthorityOperator Authority = "operator"
)

// Remedy describes a command for a reader with the required authority.
type Remedy struct {
	Command           string    `json:"command"`
	RequiredAuthority Authority `json:"required_authority"`
}

func (r *Remedy) Valid() bool {
	return r != nil && (r.RequiredAuthority == AuthorityAgent || r.RequiredAuthority == AuthorityOperator) &&
		strings.TrimSpace(r.Command) != "" && strings.IndexFunc(r.Command, unicode.IsControl) < 0 &&
		!strings.ContainsAny(r.Command, "\u2028\u2029")
}
