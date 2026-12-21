package review

import (
	"encoding/json"
	"fmt"
	"wefthq.dev/weft/core/jsonstrict"

	coregate "wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
)

const StructuralPreconditionPassed = "STRUCTURAL_PRECONDITION_PASSED"

const (
	KBConstraintCheckName         = "KBConstraintGate"
	ReasonKBSearchUnavailable     = "KB decision search unavailable"
	ReasonNoSearchableDesignTerms = "no searchable design terms"
	ReasonKBDecisionUncheckable   = "KB decision cannot be assessed"
)

// StructuralCheck records a rule invocation, including incomplete checks.
type StructuralCheck struct {
	Name      string `json:"name"`
	Completed bool   `json:"completed"`
	Error     string `json:"error,omitempty"`
}

// StructuralDesignReviewResult contains structural evidence, never a content score.
type StructuralDesignReviewResult struct {
	Unevaluated      []UnevaluatedDimension `json:"unevaluated,omitempty"`
	Source           string                 `json:"source"`
	ReviewScope      string                 `json:"review_scope"`
	ReviewMethod     string                 `json:"review_method"`
	ChecksRun        []string               `json:"checks_run"`
	CheckResults     []StructuralCheck      `json:"check_results"`
	ContentEvaluated bool                   `json:"content_evaluated"`
	ApprovalRequired bool                   `json:"approval_required"`
	StatusTransition *string                `json:"status_transition"`
	UnableToEvaluate bool                   `json:"unable_to_evaluate"`
	Disposition      string                 `json:"disposition"`
	Findings         []Finding              `json:"findings"`
	Summary          string                 `json:"summary"`
	Limitations      []string               `json:"limitations"`
}

func (r StructuralDesignReviewResult) Status() string {
	switch r.Disposition {
	case StructuralPreconditionPassed:
		return "structural_precondition_passed"
	case DispositionNeedsRevision:
		return "needs_revision"
	default:
		return "unable_to_evaluate"
	}
}

// AttestationRequiredViolation is the violation type a structural design gate
// always reports, because it never passes on its own.
const AttestationRequiredViolation = "attestation_required"

// GateViolations converts the findings to gate violations and always adds the
// reason the gate cannot pass: approval needs an independent attestation. A
// clean structural pass has no findings, and without this a failed gate would
// report zero violations and no explanation.
func (r StructuralDesignReviewResult) GateViolations() []coregate.Violation {
	vs := make([]coregate.Violation, 0, len(r.Findings)+1)
	for _, f := range r.Findings {
		vs = append(vs, coregate.Violation{Type: f.Category, Description: f.Message, Severity: f.Severity, Remedy: findingRemedy(f, "design_review")})
	}
	return append(vs, coregate.Violation{
		Type:        AttestationRequiredViolation,
		Description: "design review is a structural check and never approves; an independent reviewer (neither the design's author nor the task's current claimant) must record a verdict with designs attest",
		Severity:    "HIGH",
	})
}

// ToCoreResult deliberately refuses approval: structural evidence requires an independent verdict.
func (r StructuralDesignReviewResult) ToCoreResult(name string) (*coreresult.Result, error) {
	if name == "" {
		return nil, fmt.Errorf("structural review gate name is required")
	}
	r.Findings = WithFindingRecommendations(r.Findings)
	details, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	cr := &coreresult.Result{GateName: name, Passed: false, Reason: r.Summary, Details: details}
	for _, f := range r.Findings {
		cr.Violations = append(cr.Violations, coreresult.Violation{Type: f.Category, Description: f.Message, Severity: f.Severity, Remedy: findingRemedy(f, "design_review")})
	}
	return cr, nil
}

func StructuralDesignReviewFromCore(cr *coreresult.Result) (*StructuralDesignReviewResult, error) {
	if cr == nil || len(cr.Details) == 0 {
		return nil, fmt.Errorf("structural design review details are required")
	}
	var r StructuralDesignReviewResult
	if err := jsonstrict.Decode(cr.Details, &r); err != nil {
		return nil, err
	}
	return validateStructuralDesignResult(&r, cr.Details)
}

func validateStructuralDesignResult(result *StructuralDesignReviewResult, raw []byte) (*StructuralDesignReviewResult, error) {
	if result == nil {
		return nil, fmt.Errorf("structural result is required")
	}
	r := *result
	if r.ReviewScope != "structural" || r.ReviewMethod != "rule_based" || r.ContentEvaluated || !r.ApprovalRequired || r.StatusTransition != nil {
		return nil, fmt.Errorf("expected scoreless structural design review, not an approval")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if _, ok := fields["score"]; ok {
		return nil, fmt.Errorf("structural design review must not contain a score")
	}
	if _, ok := fields["status_transition"]; !ok {
		return nil, fmt.Errorf("structural result requires explicit null status_transition")
	}
	if r.Disposition != DispositionUnableToEvaluate {
		if r.UnableToEvaluate || len(r.ChecksRun) == 0 || len(r.CheckResults) != len(r.ChecksRun) {
			return nil, fmt.Errorf("structural result has incomplete checks")
		}
		for i, check := range r.CheckResults {
			if !check.Completed || check.Error != "" || check.Name != r.ChecksRun[i] {
				return nil, fmt.Errorf("structural result has incomplete check %q", check.Name)
			}
		}
	} else if !r.UnableToEvaluate {
		return nil, fmt.Errorf("unable-to-evaluate result must declare inability")
	}
	switch r.Disposition {
	case StructuralPreconditionPassed, DispositionNeedsRevision, DispositionUnableToEvaluate:
	default:
		return nil, fmt.Errorf("invalid structural disposition %q", r.Disposition)
	}
	return &r, nil
}

// IsStructuralDesignEvidence rejects structural receipts even when a verdict was mislabeled approved.
func IsStructuralDesignEvidence(evidence string) bool {
	kind, err := DecodeDesignEvidenceKind(evidence)
	return err == nil && kind == "design_structural_review"
}

func findingRemedy(f Finding, gateName string) *coreresult.Remedy {
	if f.Remedy != nil && f.Remedy.Valid() {
		return f.Remedy
	}
	return remedy.DefaultForGate(gateName)
}
