package design

import (
	"context"
	"testing"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// completeDocument returns a fully populated design document with all required
// sections, non-empty content, alternatives_considered, and phases.
func completeDocument() map[string]interface{} {
	return map[string]interface{}{
		"problem_analysis": map[string]interface{}{
			"context":      "Users need faster onboarding",
			"requirements": map[string]interface{}{"must_have": "self-service signup"},
			"constraints":  []interface{}{"budget under $10k"},
			"assumptions":  []interface{}{"users have email"},
		},
		"proposed_solution": map[string]interface{}{
			"approach":     "Wizard-based flow with progressive disclosure",
			"architecture": map[string]interface{}{"frontend": "React", "backend": "Go"},
			"alternatives_considered": []interface{}{
				map[string]interface{}{"name": "Single-page form", "reason_rejected": "Too overwhelming"},
			},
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

func TestStructuralGate_CompleteDocument_NoHighFindings(t *testing.T) {
	g := NewStructuralGate()
	input := DesignInput{
		Document: completeDocument(),
		TaskID:   "task-123",
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, f := range findings {
		if f.Severity == "CRITICAL" || f.Severity == "HIGH" {
			t.Errorf("expected no CRITICAL/HIGH findings for complete document, got: severity=%s category=%s message=%s",
				f.Severity, f.Category, f.Message)
		}
	}
}

func TestStructuralGate_MissingRequiredSection_CriticalCompleteness(t *testing.T) {
	tests := []struct {
		name    string
		missing string
	}{
		{"missing problem_analysis", "problem_analysis"},
		{"missing proposed_solution", "proposed_solution"},
		{"missing implementation_plan", "implementation_plan"},
		{"missing technical_decisions", "technical_decisions"},
		{"missing testing_strategy", "testing_strategy"},
		{"missing risk_assessment", "risk_assessment"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			doc := completeDocument()
			delete(doc, tc.missing)

			g := NewStructuralGate()
			findings, err := g.Check(context.Background(), DesignInput{
				Document: doc,
				TaskID:   "task-456",
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			found := false
			for _, f := range findings {
				if f.Severity == "CRITICAL" && f.Category == "Completeness" {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("expected CRITICAL finding with category 'Completeness' when %s is missing; got findings: %v",
					tc.missing, findings)
			}
		})
	}
}

func TestStructuralGate_EmptySectionContent_HighDepth(t *testing.T) {
	tests := []struct {
		name    string
		section string
		value   interface{}
	}{
		{"empty map for problem_analysis", "problem_analysis", map[string]interface{}{}},
		{"empty string for proposed_solution", "proposed_solution", ""},
		{"nil for implementation_plan", "implementation_plan", nil},
		{"empty map for technical_decisions", "technical_decisions", map[string]interface{}{}},
		{"empty slice for testing_strategy", "testing_strategy", []interface{}{}},
		{"nil for risk_assessment", "risk_assessment", nil},
		{"empty slice for problem_analysis", "problem_analysis", []interface{}{}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			doc := completeDocument()
			doc[tc.section] = tc.value

			g := NewStructuralGate()
			findings, err := g.Check(context.Background(), DesignInput{
				Document: doc,
				TaskID:   "task-789",
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			found := false
			for _, f := range findings {
				if f.Severity == "HIGH" && f.Category == "Depth" {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("expected HIGH finding with category 'Depth' when %s is %v; got findings: %v",
					tc.section, tc.value, findings)
			}
		})
	}
}

func TestStructuralGate_WhitespaceOnlySection_HighDepth(t *testing.T) {
	// Pins intentional R3 stdio gate-unification (PR #629) alignment: StructuralGate
	// adopts the trimmed emptiness predicate shared with the stdio gates
	// (previously whitespace-only content was silently accepted).
	doc := completeDocument()
	doc["proposed_solution"] = "   \n\t"

	g := NewStructuralGate()
	findings, err := g.Check(context.Background(), DesignInput{
		Document: doc,
		TaskID:   "task-whitespace",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, f := range findings {
		if f.Severity == "HIGH" && f.Category == "Depth" {
			return
		}
	}
	t.Fatalf("expected HIGH finding with category 'Depth' for whitespace-only proposed_solution; got findings: %v", findings)
}

func TestStructuralGate_MissingAlternativesConsidered_MediumTradeoffAnalysis(t *testing.T) {
	tests := []struct {
		name             string
		proposedSolution interface{}
	}{
		{
			"no alternatives_considered key",
			map[string]interface{}{
				"approach": "Direct implementation",
			},
		},
		{
			"empty alternatives_considered",
			map[string]interface{}{
				"approach":                "Direct implementation",
				"alternatives_considered": []interface{}{},
			},
		},
		{
			"proposed_solution is a string (not a map)",
			"just a plain string approach",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			doc := completeDocument()
			doc["proposed_solution"] = tc.proposedSolution

			g := NewStructuralGate()
			findings, err := g.Check(context.Background(), DesignInput{
				Document: doc,
				TaskID:   "task-alt",
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			found := false
			for _, f := range findings {
				if f.Severity == "MEDIUM" && f.Category == "Trade-off Analysis" {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("expected MEDIUM finding with category 'Trade-off Analysis'; got findings: %v", findings)
			}
		})
	}
}

func TestStructuralGate_MissingPhases_MediumActionability(t *testing.T) {
	tests := []struct {
		name               string
		implementationPlan interface{}
	}{
		{
			"no phases key",
			map[string]interface{}{
				"description": "We will build it",
			},
		},
		{
			"empty phases",
			map[string]interface{}{
				"phases": []interface{}{},
			},
		},
		{
			"implementation_plan is a string (not a map)",
			"just do it in one step",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			doc := completeDocument()
			doc["implementation_plan"] = tc.implementationPlan

			g := NewStructuralGate()
			findings, err := g.Check(context.Background(), DesignInput{
				Document: doc,
				TaskID:   "task-phases",
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			found := false
			for _, f := range findings {
				if f.Severity == "MEDIUM" && f.Category == "Actionability" {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("expected MEDIUM finding with category 'Actionability'; got findings: %v", findings)
			}
		})
	}
}

func TestStructuralGate_StringWithXMLTags_NoFinding(t *testing.T) {
	// When sections are flat strings (XML-tag format from weft), the gate should
	// detect nested XML tags like <alternatives_considered> within the string.
	doc := completeDocument()
	doc["proposed_solution"] = "We will use a wizard approach <alternatives_considered>Single-page form was too complex</alternatives_considered>"
	doc["implementation_plan"] = "Build incrementally <phases>Phase 1: skeleton, Phase 2: polish</phases>"

	g := NewStructuralGate()
	findings, err := g.Check(context.Background(), DesignInput{
		Document: doc,
		TaskID:   "task-xml",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, f := range findings {
		if f.Category == "Trade-off Analysis" {
			t.Errorf("should NOT produce Trade-off Analysis finding when <alternatives_considered> tag present in string, got: %+v", f)
		}
		if f.Category == "Actionability" {
			t.Errorf("should NOT produce Actionability finding when <phases> tag present in string, got: %+v", f)
		}
	}
}

func TestStructuralGate_Name(t *testing.T) {
	g := NewStructuralGate()
	if got := g.Name(); got != "StructuralGate" {
		t.Errorf("Name() = %q, want %q", got, "StructuralGate")
	}
}

func TestStructuralGate_ImplementsGateInterface(t *testing.T) {
	// Verify at test time that StructuralGate satisfies gate.Gate[DesignInput].
	var _ gate.Gate[DesignInput] = (*StructuralGate)(nil)
}

func TestDesignDimensions_Weights(t *testing.T) {
	// Verify dimensions are defined and weights sum to 1.0.
	if len(DesignDimensions) == 0 {
		t.Fatal("DesignDimensions should not be empty")
	}

	var total float64
	for _, d := range DesignDimensions {
		total += d.Weight
	}
	// Allow small floating-point tolerance.
	if total < 0.99 || total > 1.01 {
		t.Errorf("DesignDimensions weights sum to %f, want ~1.0", total)
	}

	// Pin the exact 7-dimension set and weights. The Security dimension is the
	// new entry and Constraint Coverage is its donor; both are named here so an
	// unintended weight drift fails rather than passing a bare sum check.
	want := map[string]float64{
		"Completeness":        0.25,
		"Trade-off Analysis":  0.15,
		"Actionability":       0.20,
		"Task Alignment":      0.15,
		"Depth":               0.10,
		"Constraint Coverage": 0.10,
		"Security":            0.05,
	}
	if len(DesignDimensions) != len(want) {
		t.Errorf("DesignDimensions has %d entries, want %d", len(DesignDimensions), len(want))
	}
	for _, d := range DesignDimensions {
		w, ok := want[d.Name]
		if !ok {
			t.Errorf("DesignDimensions has unexpected dimension %q", d.Name)
			continue
		}
		if d.Weight != w {
			t.Errorf("dimension %q weight = %v, want %v", d.Name, d.Weight, w)
		}
	}
}

func TestStructuralGate_EmptyDocument_AllRequiredMissing(t *testing.T) {
	g := NewStructuralGate()
	findings, err := g.Check(context.Background(), DesignInput{
		Document: map[string]interface{}{},
		TaskID:   "task-empty",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	critCount := 0
	for _, f := range findings {
		if f.Severity == "CRITICAL" && f.Category == "Completeness" {
			critCount++
		}
	}
	if critCount != 6 {
		t.Errorf("expected 6 CRITICAL/Completeness findings for empty document, got %d; findings: %v",
			critCount, findings)
	}
}
