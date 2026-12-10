package design

import (
	"encoding/json"
	"fmt"
	"strings"
)

// SectionFacts captures the canonical structural facts about one required
// design-document section. This is the SINGLE canonical section-checking core
// behind the stdio plan_structure/design_completeness gates
// (internal/gates/structural.go) and the review-pipeline StructuralGate.
// Consumers map facts to their own violation/finding vocabulary, and those
// mapping layers (messages/types/severities) are each consumer's wire contract
// and stay local to the consumer. See the R3 stdio gate unification (PR #629).
type SectionFacts struct {
	Section    string
	Present    bool
	Empty      bool
	FlatLength int
}

// RequiredSectionFacts evaluates doc against the canonical RequiredSections
// and returns one SectionFacts entry per required section, in RequiredSections
// order.
func RequiredSectionFacts(doc map[string]interface{}) []SectionFacts {
	facts := make([]SectionFacts, 0, len(RequiredSections))
	for _, section := range RequiredSections {
		val, ok := doc[section]
		fact := SectionFacts{
			Section: section,
			Present: ok,
			Empty:   true,
		}
		if ok {
			fact.Empty = emptyValue(val)
			fact.FlatLength = len(flattenToString(val))
		}
		facts = append(facts, fact)
	}
	return facts
}

// emptyValue returns true if the value has no meaningful content.
func emptyValue(v interface{}) bool {
	if v == nil {
		return true
	}
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val) == ""
	case map[string]interface{}:
		return len(val) == 0
	case []interface{}:
		return len(val) == 0
	default:
		return false
	}
}

// flattenToString converts a value to a flat string representation for length checking.
func flattenToString(v interface{}) string {
	if v == nil {
		return ""
	}
	switch val := v.(type) {
	case string:
		return val
	case map[string]interface{}:
		b, _ := json.Marshal(val)
		return string(b)
	case []interface{}:
		b, _ := json.Marshal(val)
		return string(b)
	default:
		return fmt.Sprintf("%v", val)
	}
}
