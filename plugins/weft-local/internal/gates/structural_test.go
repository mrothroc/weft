package gates

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/gate"
)

// ── PlanStructureGate tests ─────────────────────────────────────────────

func TestStructuralGates_PlanStructureGate_RejectsMissingSections(t *testing.T) {
	g := &PlanStructureGate{}

	tests := []struct {
		name  string
		doc   map[string]interface{}
		wantN int // expected number of violations
	}{
		{
			name:  "all sections missing",
			doc:   map[string]interface{}{},
			wantN: 6,
		},
		{
			name: "missing problem_analysis",
			doc: map[string]interface{}{
				"proposed_solution":   "something",
				"implementation_plan": "something",
				"technical_decisions": "something",
				"testing_strategy":    "something",
				"risk_assessment":     "something",
			},
			wantN: 1,
		},
		{
			name: "missing proposed_solution and implementation_plan",
			doc: map[string]interface{}{
				"problem_analysis":    "exists",
				"technical_decisions": "exists",
				"testing_strategy":    "exists",
				"risk_assessment":     "exists",
			},
			wantN: 2,
		},
		{
			name: "missing risk_assessment",
			doc: map[string]interface{}{
				"problem_analysis":    "exists",
				"proposed_solution":   "exists",
				"implementation_plan": "exists",
				"technical_decisions": "exists",
				"testing_strategy":    "exists",
			},
			wantN: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result, err := g.Check(context.Background(), gate.StageOutput{
				Stage: "design",
				Data:  tc.doc,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if result.Passed {
				t.Error("expected gate to fail but it passed")
			}
			if len(result.Violations) != tc.wantN {
				t.Errorf("expected %d violations, got %d: %+v", tc.wantN, len(result.Violations), result.Violations)
			}
			for _, v := range result.Violations {
				if v.Type != "completeness" {
					t.Errorf("expected violation type 'completeness', got %q", v.Type)
				}
			}
		})
	}
}

func TestStructuralGates_PlanStructureGate_RejectsEmptySections(t *testing.T) {
	g := &PlanStructureGate{}

	doc := map[string]interface{}{
		"problem_analysis":    "",
		"proposed_solution":   map[string]interface{}{},
		"implementation_plan": nil,
		"technical_decisions": "",
		"testing_strategy":    map[string]interface{}{},
		"risk_assessment":     nil,
	}

	result, err := g.Check(context.Background(), gate.StageOutput{
		Stage: "design",
		Data:  doc,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Passed {
		t.Error("expected gate to fail for empty sections")
	}
	if len(result.Violations) != 6 {
		t.Errorf("expected 6 violations for empty sections, got %d: %+v", len(result.Violations), result.Violations)
	}
}

func TestStructuralGates_PlanStructureGate_AcceptsCompletePlan(t *testing.T) {
	g := &PlanStructureGate{}

	doc := completeDesignDoc()
	result, err := g.Check(context.Background(), gate.StageOutput{
		Stage: "design",
		Data:  doc,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Passed {
		t.Errorf("expected gate to pass for complete document, violations: %+v", result.Violations)
	}
	if len(result.Violations) != 0 {
		t.Errorf("expected no violations, got %d", len(result.Violations))
	}
}

func TestStructuralGates_PlanStructureGate_AcceptsJSONString(t *testing.T) {
	g := &PlanStructureGate{}

	jsonStr := `{
		"problem_analysis": "Users need faster onboarding",
		"proposed_solution": "Wizard-based flow",
		"implementation_plan": "Build in phases",
		"technical_decisions": "Use existing workflow primitives",
		"testing_strategy": "Unit and integration coverage",
		"risk_assessment": "Risk is limited to rollout sequencing"
	}`

	result, err := g.Check(context.Background(), gate.StageOutput{
		Stage: "design",
		Data:  jsonStr,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Passed {
		t.Errorf("expected gate to pass for JSON string input, violations: %+v", result.Violations)
	}
}

// ── DesignCompletenessGate tests ────────────────────────────────────────

func TestStructuralGates_DesignCompletenessGate_RejectsThinSections(t *testing.T) {
	g := &DesignCompletenessGate{}

	doc := map[string]interface{}{
		"problem_analysis":    "short", // 5 chars < 10
		"proposed_solution":   "tiny",  // 4 chars < 10
		"implementation_plan": "small", // 5 chars < 10
		"technical_decisions": "brief", // 5 chars < 10
		"testing_strategy":    "thin",  // 4 chars < 10
		"risk_assessment":     "risk",  // 4 chars < 10
	}

	result, err := g.Check(context.Background(), gate.StageOutput{
		Stage: "design",
		Data:  doc,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Passed {
		t.Error("expected gate to fail for thin sections")
	}
	depthCount := 0
	for _, v := range result.Violations {
		if v.Type == "depth" {
			depthCount++
		}
	}
	if depthCount != 6 {
		t.Errorf("expected 6 depth violations, got %d: %+v", depthCount, result.Violations)
	}
}

func TestStructuralGates_DesignCompletenessGate_RejectsMissingSections(t *testing.T) {
	g := &DesignCompletenessGate{}

	tests := []struct {
		name  string
		doc   map[string]interface{}
		wantN int
	}{
		{
			name:  "all sections missing",
			doc:   map[string]interface{}{},
			wantN: 6,
		},
		{
			name: "missing risk_assessment",
			doc: map[string]interface{}{
				"problem_analysis":    "Users need faster onboarding workflows",
				"proposed_solution":   "Wizard-based flow with progressive disclosure",
				"implementation_plan": "Build the workflow in phases",
				"technical_decisions": "Use existing workflow primitives",
				"testing_strategy":    "Unit and integration coverage",
			},
			wantN: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result, err := g.Check(context.Background(), gate.StageOutput{
				Stage: "design",
				Data:  tc.doc,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if result.Passed {
				t.Error("expected gate to fail for missing sections")
			}
			if len(result.Violations) != tc.wantN {
				t.Errorf("expected %d violations, got %d: %+v", tc.wantN, len(result.Violations), result.Violations)
			}
		})
	}
}

func TestStructuralGates_DesignCompletenessGate_AcceptsSubstantiveContent(t *testing.T) {
	g := &DesignCompletenessGate{}

	doc := completeDesignDoc()
	result, err := g.Check(context.Background(), gate.StageOutput{
		Stage: "design",
		Data:  doc,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Passed {
		t.Errorf("expected gate to pass for substantive content, violations: %+v", result.Violations)
	}
}

// ── helpers ─────────────────────────────────────────────────────────────

func completeDesignDoc() map[string]interface{} {
	return map[string]interface{}{
		"problem_analysis": map[string]interface{}{
			"context":      "Users need faster onboarding workflows",
			"requirements": map[string]interface{}{"must_have": "self-service signup"},
			"constraints":  []interface{}{"budget under $10k"},
		},
		"proposed_solution": map[string]interface{}{
			"approach":     "Wizard-based flow with progressive disclosure",
			"architecture": map[string]interface{}{"frontend": "React", "backend": "Go"},
		},
		"implementation_plan": map[string]interface{}{
			"phases": []interface{}{
				map[string]interface{}{"name": "Phase 1", "description": "Build wizard skeleton"},
			},
		},
		"technical_decisions": map[string]interface{}{
			"patterns": []interface{}{"wizard pattern"},
		},
		"testing_strategy": map[string]interface{}{
			"unit_tests": map[string]interface{}{"coverage": "80%"},
		},
		"risk_assessment": map[string]interface{}{
			"identified_risks": []interface{}{"scope creep"},
		},
	}
}
