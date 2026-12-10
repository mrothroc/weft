package design

import "testing"

func TestRequiredSectionFacts(t *testing.T) {
	tests := []struct {
		name            string
		value           interface{}
		deleteSection   bool
		wantPresent     bool
		checkEmpty      bool
		wantEmpty       bool
		checkFlatLength bool
		wantFlatLength  int
	}{
		{
			name:            "missing key",
			deleteSection:   true,
			wantPresent:     false,
			checkFlatLength: true,
			wantFlatLength:  0,
		},
		{
			name:        "nil value",
			value:       nil,
			wantPresent: true,
			checkEmpty:  true,
			wantEmpty:   true,
		},
		{
			name:            "empty string",
			value:           "",
			wantPresent:     true,
			checkEmpty:      true,
			wantEmpty:       true,
			checkFlatLength: true,
			wantFlatLength:  0,
		},
		{
			name:            "whitespace-only string",
			value:           "   \n\t",
			wantPresent:     true,
			checkEmpty:      true,
			wantEmpty:       true,
			checkFlatLength: true,
			wantFlatLength:  len("   \n\t"),
		},
		{
			name:            "empty map",
			value:           map[string]interface{}{},
			wantPresent:     true,
			checkEmpty:      true,
			wantEmpty:       true,
			checkFlatLength: true,
			wantFlatLength:  len("{}"),
		},
		{
			name:            "empty slice",
			value:           []interface{}{},
			wantPresent:     true,
			checkEmpty:      true,
			wantEmpty:       true,
			checkFlatLength: true,
			wantFlatLength:  len("[]"),
		},
		{
			name:            "short string",
			value:           "abc",
			wantPresent:     true,
			checkEmpty:      true,
			wantEmpty:       false,
			checkFlatLength: true,
			wantFlatLength:  len("abc"),
		},
		{
			name:            "long string",
			value:           "at least ten",
			wantPresent:     true,
			checkEmpty:      true,
			wantEmpty:       false,
			checkFlatLength: true,
			wantFlatLength:  len("at least ten"),
		},
		{
			name:            "map value",
			value:           map[string]interface{}{"k": "v"},
			wantPresent:     true,
			checkEmpty:      true,
			wantEmpty:       false,
			checkFlatLength: true,
			wantFlatLength:  len(`{"k":"v"}`),
		},
		{
			name:            "slice value",
			value:           []interface{}{"x"},
			wantPresent:     true,
			checkEmpty:      true,
			wantEmpty:       false,
			checkFlatLength: true,
			wantFlatLength:  len(`["x"]`),
		},
		{
			name:            "number value",
			value:           float64(42),
			wantPresent:     true,
			checkEmpty:      true,
			wantEmpty:       false,
			checkFlatLength: true,
			wantFlatLength:  len("42"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			doc := completeSectionFactsDocument()
			if tc.deleteSection {
				delete(doc, "proposed_solution")
			} else {
				doc["proposed_solution"] = tc.value
			}

			fact, ok := sectionFactByName(RequiredSectionFacts(doc), "proposed_solution")
			if !ok {
				t.Fatalf("RequiredSectionFacts missing proposed_solution fact")
			}

			if fact.Present != tc.wantPresent {
				t.Fatalf("Present = %v, want %v", fact.Present, tc.wantPresent)
			}
			if tc.checkEmpty && fact.Empty != tc.wantEmpty {
				t.Fatalf("Empty = %v, want %v", fact.Empty, tc.wantEmpty)
			}
			if tc.checkFlatLength && fact.FlatLength != tc.wantFlatLength {
				t.Fatalf("FlatLength = %d, want %d", fact.FlatLength, tc.wantFlatLength)
			}
		})
	}
}

func TestRequiredSectionFacts_EmptyDocOrder(t *testing.T) {
	facts := RequiredSectionFacts(map[string]interface{}{})
	if len(facts) != 6 {
		t.Fatalf("RequiredSectionFacts returned %d facts, want 6", len(facts))
	}
	for i, section := range RequiredSections {
		if facts[i].Section != section {
			t.Fatalf("facts[%d].Section = %q, want %q", i, facts[i].Section, section)
		}
	}
}

func completeSectionFactsDocument() map[string]interface{} {
	return map[string]interface{}{
		"problem_analysis":    "problem",
		"proposed_solution":   "solution",
		"implementation_plan": "plan",
		"technical_decisions": "decisions",
		"testing_strategy":    "tests",
		"risk_assessment":     "risks",
	}
}

func sectionFactByName(facts []SectionFacts, section string) (SectionFacts, bool) {
	for _, fact := range facts {
		if fact.Section == section {
			return fact, true
		}
	}
	return SectionFacts{}, false
}
