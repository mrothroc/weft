package gates

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
)

// CHARACTERIZATION: the E1 3-vs-6 divergence was RESOLVED by the E3
// the R3 E3 design-section adjudication (PR #616): gates now require the same six
// sections as store-time validators, single-sourced from
// sharedhandlers/designs.CanonicalSections()/RequiredSections().

func TestCharacterization_RequiredDesignSectionsOrder(t *testing.T) {
	want := []string{
		"problem_analysis",
		"proposed_solution",
		"implementation_plan",
		"technical_decisions",
		"testing_strategy",
		"risk_assessment",
	}
	if !reflect.DeepEqual(designgate.RequiredSections, want) {
		t.Fatalf("designgate.RequiredSections = %#v, want %#v", designgate.RequiredSections, want)
	}
}

func TestCharacterization_PlanStructureGateRejectsThreeSectionOnlyDocument(t *testing.T) {
	doc := map[string]interface{}{
		"problem_analysis":    "Problem",
		"proposed_solution":   "Solution",
		"implementation_plan": "Plan",
	}

	result, err := (&PlanStructureGate{}).Check(context.Background(), gate.StageOutput{
		Stage: "design",
		Data:  doc,
	})
	if err != nil {
		t.Fatalf("PlanStructureGate.Check returned error: %v", err)
	}
	if result.Passed {
		t.Fatalf("PlanStructureGate.Check passed three-section-only doc")
	}
	wantMissing := map[string]bool{
		"technical_decisions": false,
		"testing_strategy":    false,
		"risk_assessment":     false,
	}
	completenessCritical := 0
	for _, violation := range result.Violations {
		if violation.Type != "completeness" || violation.Severity != "critical" {
			continue
		}
		completenessCritical++
		for section := range wantMissing {
			if strings.Contains(violation.Description, section) {
				wantMissing[section] = true
			}
		}
	}
	if completenessCritical != 3 {
		t.Fatalf("PlanStructureGate.Check emitted %d critical completeness violations, want 3: %+v",
			completenessCritical, result.Violations)
	}
	for section, found := range wantMissing {
		if !found {
			t.Fatalf("PlanStructureGate.Check missing critical completeness violation for %s: %+v",
				section, result.Violations)
		}
	}
}
