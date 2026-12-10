package service

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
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
	if !reflect.DeepEqual(requiredDesignSections, want) {
		t.Fatalf("requiredDesignSections = %#v, want %#v", requiredDesignSections, want)
	}
}

func TestCharacterization_ValidateDesignContentRejectsThreeSectionOnlyDocument(t *testing.T) {
	content := strings.Join([]string{
		"<problem_analysis>Problem</problem_analysis>",
		"<proposed_solution>Solution</proposed_solution>",
		"<implementation_plan>Plan</implementation_plan>",
	}, "\n")

	err := validateDesignContent(content)
	if err == nil {
		t.Fatal("validateDesignContent accepted a three-section-only document")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("validateDesignContent error = %v, want model.ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), "missing required section <technical_decisions>") {
		t.Fatalf("validateDesignContent error = %v, want first missing six-section field", err)
	}
}
