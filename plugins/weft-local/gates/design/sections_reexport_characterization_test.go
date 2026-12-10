package design

import (
	"reflect"
	"testing"
)

// CHARACTERIZATION: the E1 3-vs-6 divergence was RESOLVED by the E3
// the R3 E3 design-section adjudication (PR #616): gates now require the same six
// sections as store-time validators, single-sourced from
// sharedhandlers/designs.CanonicalSections()/RequiredSections().

func TestCharacterization_ReexportedSectionsOrder(t *testing.T) {
	wantRequired := []string{
		"problem_analysis",
		"proposed_solution",
		"implementation_plan",
		"technical_decisions",
		"testing_strategy",
		"risk_assessment",
	}
	wantAll := []string{
		"problem_analysis",
		"proposed_solution",
		"implementation_plan",
		"technical_decisions",
		"testing_strategy",
		"risk_assessment",
	}

	if !reflect.DeepEqual(RequiredSections, wantRequired) {
		t.Fatalf("RequiredSections = %#v, want %#v", RequiredSections, wantRequired)
	}
	if !reflect.DeepEqual(AllSections, wantAll) {
		t.Fatalf("AllSections = %#v, want %#v", AllSections, wantAll)
	}
}
