package designs_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	shareddesigns "wefthq.dev/weft/plugins/weft-local/sharedhandlers/designs"
)

// CHARACTERIZATION: the E1 3-vs-6 divergence was RESOLVED by the E3
// the R3 E3 design-section adjudication (PR #616): gates now require the same six
// sections as store-time validators, single-sourced from
// sharedhandlers/designs.CanonicalSections()/RequiredSections().

func TestCharacterization_CanonicalAndRequiredSectionsOrder(t *testing.T) {
	want := []string{
		"problem_analysis",
		"proposed_solution",
		"implementation_plan",
		"technical_decisions",
		"testing_strategy",
		"risk_assessment",
	}
	canonical := shareddesigns.CanonicalSections()
	required := shareddesigns.RequiredSections()
	if !reflect.DeepEqual(canonical, want) {
		t.Fatalf("CanonicalSections() = %#v, want %#v", canonical, want)
	}
	if !reflect.DeepEqual(required, want) {
		t.Fatalf("RequiredSections() = %#v, want %#v", required, want)
	}
	if !reflect.DeepEqual(canonical, designgate.RequiredSections) {
		t.Fatalf("CanonicalSections() = %#v, want design gate RequiredSections %#v",
			canonical, designgate.RequiredSections)
	}
	if !reflect.DeepEqual(required, designgate.RequiredSections) {
		t.Fatalf("RequiredSections() = %#v, want design gate RequiredSections %#v",
			required, designgate.RequiredSections)
	}
}

func TestCharacterization_SectionAccessorsReturnDefensiveCopies(t *testing.T) {
	canonical := shareddesigns.CanonicalSections()
	canonical[0] = "mutated"
	if got := shareddesigns.CanonicalSections()[0]; got != "problem_analysis" {
		t.Fatalf("CanonicalSections() returned mutable backing storage, got first section %q", got)
	}

	required := shareddesigns.RequiredSections()
	required[0] = "mutated"
	if got := shareddesigns.RequiredSections()[0]; got != "problem_analysis" {
		t.Fatalf("RequiredSections() returned mutable backing storage, got first section %q", got)
	}
}

func TestCharacterization_ValidateAssembledRejectsThreeSectionOnlyDocument(t *testing.T) {
	content := strings.Join([]string{
		"<problem_analysis>Problem</problem_analysis>",
		"<proposed_solution>Solution</proposed_solution>",
		"<implementation_plan>Plan</implementation_plan>",
	}, "\n")

	err := shareddesigns.ValidateAssembled(content)
	if err == nil {
		t.Fatal("ValidateAssembled accepted a three-section-only document")
	}
	if !errors.Is(err, shareddesigns.ErrInvalid) {
		t.Fatalf("ValidateAssembled error = %v, want ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), "missing required section <technical_decisions>") {
		t.Fatalf("ValidateAssembled error = %v, want first missing six-section field", err)
	}
}
