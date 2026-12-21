package gates

import (
	"context"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// DesignApprovalInput is the evidence required to approve a design review.
// JSON tags are the in-process gate boundary (decoded from json.RawMessage
// by core/process.CoreJSONGateFactory), not a cross-plugin wire shape.
type DesignApprovalInput struct {
	ApprovalSource string                 `json:"approval_source,omitempty"`
	DesignID       string                 `json:"design_id"`
	ReviewFindings []pluginreview.Finding `json:"review_findings"`
	Score          float64                `json:"score"`
	Threshold      float64                `json:"threshold"`
}

// DesignPermissionInput adapts validated local authority to the existing
// transition gate. Score is a binary permission projection, not a quality score.
func DesignPermissionInput(id string, approval designapproval.Resolution) DesignApprovalInput {
	input := DesignApprovalInput{DesignID: id, Threshold: 100, ApprovalSource: approval.ApprovalSource}
	if approval.SatisfiesReview() {
		input.Score = input.Threshold
	} else {
		input.ReviewFindings = []pluginreview.Finding{{Severity: "HIGH", Category: "review", ActionClass: workflow.ActionHumanDecision, Recommendation: new(""), Message: fmt.Sprintf("approval_source=%s rule=%s; run designs review and designs attest with an independent agent or human reviewer", approval.ApprovalSource, approval.Rule)}}
	}
	return input
}

// DesignReviewCleanGate verifies a design has no actionable review findings
// and that its review score meets the required threshold.
type DesignReviewCleanGate struct{}

func NewDesignReviewCleanGate() *DesignReviewCleanGate { return &DesignReviewCleanGate{} }

func (g *DesignReviewCleanGate) Name() string        { return "DesignReviewCleanGate" }
func (g *DesignReviewCleanGate) Type() gate.GateType { return gate.Deterministic }

func (g *DesignReviewCleanGate) Check(_ context.Context, output gate.StageOutput) (gate.GateResult, error) {
	input, ok := output.Data.(DesignApprovalInput)
	if !ok {
		return gate.GateResult{}, fmt.Errorf("DesignReviewCleanGate: expected DesignApprovalInput, got %T", output.Data)
	}

	res := gate.GateResult{GateName: g.Name()}
	if input.ApprovalSource == model.DesignApprovalOperatorOverride {
		res.Violations = []gate.Violation{{Type: "design_operator_override", Severity: "high", Description: "operator override provides no independent review evidence", Remedy: designAttestRemedy(input.DesignID)}}
		res.Annotations = []any{workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision}}
		return res, nil
	}

	for _, finding := range input.ReviewFindings {
		if !isActionableReviewSeverity(finding.Severity) {
			continue
		}
		res.Violations = append(res.Violations, gate.Violation{
			Type: "design_review",
			Description: fmt.Sprintf(
				"design %s has actionable review finding [%s] %s",
				input.DesignID,
				normalizeReviewSeverity(finding.Severity),
				strings.TrimSpace(finding.Message),
			),
			Severity: normalizeViolationSeverity(finding.Severity),
			Remedy:   designAttestRemedy(input.DesignID),
		})
		res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
	}

	if input.Score < input.Threshold {
		res.Violations = append(res.Violations, gate.Violation{
			Type: "review_score",
			Description: fmt.Sprintf(
				"design %s review score %.2f is below threshold %.2f",
				input.DesignID, input.Score, input.Threshold,
			),
			Severity: "high",
			Remedy:   designAttestRemedy(input.DesignID),
		})
		res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
	}

	res.Passed = len(res.Violations) == 0
	return res, nil
}

func isActionableReviewSeverity(severity string) bool {
	switch strings.ToUpper(strings.TrimSpace(severity)) {
	case "", "INFO", "LOW", "SUGGESTION":
		return false
	default:
		return true
	}
}

func normalizeReviewSeverity(severity string) string {
	switch strings.ToUpper(strings.TrimSpace(severity)) {
	case "CRITICAL":
		return "critical"
	case "HIGH":
		return "high"
	case "MEDIUM", "WARNING":
		return "medium"
	case "LOW", "SUGGESTION":
		return "low"
	case "INFO":
		return "info"
	default:
		return "high"
	}
}

func normalizeViolationSeverity(severity string) string {
	switch normalizeReviewSeverity(severity) {
	case "critical":
		return "critical"
	case "high":
		return "high"
	case "medium":
		return "medium"
	case "low":
		return "low"
	default:
		return "info"
	}
}

func designAttestRemedy(designID string) *coreresult.Remedy {
	if strings.TrimSpace(designID) == "" {
		designID = "<task-id>"
	}
	return remedy.Agent(fmt.Sprintf("weft designs review --task-id %s", designID))
}

var _ gate.Gate = (*DesignReviewCleanGate)(nil)
