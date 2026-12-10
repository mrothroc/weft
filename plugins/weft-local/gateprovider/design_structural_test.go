package gateprovider

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	coregate "wefthq.dev/weft/core/gate"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
)

func TestDesignAggregateStructuralPassCannotApprove(t *testing.T) {
	content := `{"problem_analysis":"context","proposed_solution":{"approach":"existing solution","alternatives_considered":["other"]},"implementation_plan":{"phases":["implement"]},"technical_decisions":"reuse","testing_strategy":"verify","risk_assessment":"compatibility"}`
	input := designgate.DesignInput{Document: designgate.ParseSections(content), ProjectID: "project"}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	factory := (SDLCGateProvider{
		DecisionSearch: func(context.Context, string, string, int) ([]designgate.DecisionSummary, error) { return nil, nil },
	}).DesignAggregateGates()["design_review"]
	g := factory().(structuralDesignGate)
	cr, err := g.EvaluateJSON(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err = json.Unmarshal(cr.Details, &wire); err != nil {
		t.Fatal(err)
	}
	if cr.Passed || wire["disposition"] != "STRUCTURAL_PRECONDITION_PASSED" {
		t.Fatalf("structural aggregate approval: %s", cr.Details)
	}
	if _, ok := wire["score"]; ok {
		t.Fatal("aggregate content score present")
	}
	result, err := g.Check(context.Background(), coregate.StageOutput{Data: input})
	if err != nil {
		t.Fatal(err)
	}
	if result.Passed {
		t.Fatal("structural aggregate authorized approval")
	}
	// A clean structural pass has no findings, so the gate must still say
	// why it did not pass: approval needs an independent attestation.
	if !hasAttestationRequiredViolation(result.Violations) {
		t.Fatalf("failed design gate gives no reason: %+v", result.Violations)
	}

	unbound := (SDLCGateProvider{}).DesignAggregateGates()["design_review"]().(structuralDesignGate)
	_, jsonErr := unbound.EvaluateJSON(t.Context(), raw)
	_, typedErr := unbound.Check(t.Context(), coregate.StageOutput{Data: input})
	for _, evaluationErr := range []error{jsonErr, typedErr} {
		var unavailable *coregate.EvaluationError
		if !errors.As(evaluationErr, &unavailable) || unavailable.Class != coregate.UnavailabilityUnavailable {
			t.Fatalf("unconfigured design aggregate appeared callable: %v", evaluationErr)
		}
	}
}

func hasAttestationRequiredViolation(vs []coregate.Violation) bool {
	for _, v := range vs {
		// The literal pins the wire value; comparing against the constant would
		// let a renamed type pass unnoticed.
		if v.Type == "attestation_required" && v.Severity == "HIGH" && v.Description != "" {
			return true
		}
	}
	return false
}
