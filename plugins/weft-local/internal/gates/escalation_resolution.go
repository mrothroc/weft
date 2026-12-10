package gates

import (
	"context"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// EscalationResolutionInput is the evidence required to resolve an escalation.
type EscalationResolutionInput struct {
	EscalationID     string `json:"escalation_id"`
	ResolutionText   string `json:"resolution_text"`
	ResolutionOption int    `json:"resolution_option"`
	ResolvedBy       string `json:"resolved_by"`
}

// EscalationResolutionCompleteGate verifies that an escalation has enough
// resolution evidence recorded and that the resolver is stamped.
type EscalationResolutionCompleteGate struct{}

func NewEscalationResolutionCompleteGate() *EscalationResolutionCompleteGate {
	return &EscalationResolutionCompleteGate{}
}

func (g *EscalationResolutionCompleteGate) Name() string        { return "EscalationResolutionCompleteGate" }
func (g *EscalationResolutionCompleteGate) Type() gate.GateType { return gate.Deterministic }

func (g *EscalationResolutionCompleteGate) Check(_ context.Context, output gate.StageOutput) (gate.GateResult, error) {
	input, ok := output.Data.(EscalationResolutionInput)
	if !ok {
		return gate.GateResult{}, fmt.Errorf("EscalationResolutionCompleteGate: expected EscalationResolutionInput, got %T", output.Data)
	}

	res := gate.GateResult{GateName: g.Name()}

	hasResolutionText := strings.TrimSpace(input.ResolutionText) != ""
	hasResolutionOption := input.ResolutionOption >= 0
	hasResolvedBy := strings.TrimSpace(input.ResolvedBy) != ""

	if !hasResolutionText && !hasResolutionOption {
		res.Violations = append(res.Violations, gate.Violation{
			Type: "resolution_missing",
			Description: fmt.Sprintf(
				"escalation %s requires resolution_text or resolution_option before it can be resolved",
				input.EscalationID,
			),
			Severity: "critical",
		})
		res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
	}

	if !hasResolvedBy {
		res.Violations = append(res.Violations, gate.Violation{
			Type: "resolved_by_missing",
			Description: fmt.Sprintf(
				"escalation %s must record resolved_by before it can be resolved",
				input.EscalationID,
			),
			Severity: "critical",
		})
		res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
	}

	res.Passed = len(res.Violations) == 0
	return res, nil
}

var _ gate.Gate = (*EscalationResolutionCompleteGate)(nil)
