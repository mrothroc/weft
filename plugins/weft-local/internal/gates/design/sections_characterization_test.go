package design

import (
	"context"
	"reflect"
	"strings"
	"testing"

	shareddesigns "wefthq.dev/weft/plugins/weft-local/sharedhandlers/designs"
)

// CHARACTERIZATION: the E1 3-vs-6 divergence was RESOLVED by the E3
// the R3 E3 design-section adjudication (PR #616): gates now require the same six
// sections as store-time validators, single-sourced from
// sharedhandlers/designs.CanonicalSections()/RequiredSections().

func TestCharacterization_RequiredAndAllSectionsOrder(t *testing.T) {
	want := []string{
		"problem_analysis",
		"proposed_solution",
		"implementation_plan",
		"technical_decisions",
		"testing_strategy",
		"risk_assessment",
	}
	if !reflect.DeepEqual(RequiredSections, want) {
		t.Fatalf("RequiredSections = %#v, want %#v", RequiredSections, want)
	}
	if !reflect.DeepEqual(AllSections, want) {
		t.Fatalf("AllSections = %#v, want %#v", AllSections, want)
	}
	if !reflect.DeepEqual(RequiredSections, AllSections) {
		t.Fatalf("RequiredSections = %#v, want AllSections %#v", RequiredSections, AllSections)
	}
	if !reflect.DeepEqual(AllSections, shareddesigns.CanonicalSections()) {
		t.Fatalf("AllSections = %#v, want shared CanonicalSections %#v",
			AllSections, shareddesigns.CanonicalSections())
	}
}

func TestCharacterization_StructuralGateCompletenessCriticalForThreeSectionOnlyDocument(t *testing.T) {
	doc := map[string]interface{}{
		"problem_analysis": "Problem",
		"proposed_solution": map[string]interface{}{
			"alternatives_considered": []interface{}{"Alternative"},
		},
		"implementation_plan": map[string]interface{}{
			"phases": []interface{}{"Phase 1"},
		},
	}

	findings, err := NewStructuralGate().Check(context.Background(), DesignInput{
		Document: doc,
		TaskID:   "task-characterization",
	})
	if err != nil {
		t.Fatalf("StructuralGate.Check returned error: %v", err)
	}
	wantMissing := map[string]bool{
		"technical_decisions": false,
		"testing_strategy":    false,
		"risk_assessment":     false,
	}
	completenessCritical := 0
	for _, finding := range findings {
		if finding.Severity == "CRITICAL" && finding.Category == "Completeness" {
			completenessCritical++
			for section := range wantMissing {
				if strings.Contains(finding.Message, section) {
					wantMissing[section] = true
				}
			}
		}
	}
	if completenessCritical != 3 {
		t.Fatalf("StructuralGate.Check emitted %d CRITICAL/Completeness findings, want 3: %+v",
			completenessCritical, findings)
	}
	for section, found := range wantMissing {
		if !found {
			t.Fatalf("StructuralGate.Check missing CRITICAL/Completeness finding for %s: %+v",
				section, findings)
		}
	}
}
