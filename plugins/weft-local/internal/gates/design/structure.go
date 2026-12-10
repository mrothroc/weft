package design

import (
	"context"
	"fmt"
	"strings"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
	shareddesigns "wefthq.dev/weft/plugins/weft-local/sharedhandlers/designs"
)

// RequiredSections lists the top-level keys that every design document must contain.
// It is the full six-section contract single-sourced from sharedhandlers/designs
// per the R3 E3 design-section adjudication (PR #616).
var RequiredSections = shareddesigns.RequiredSections()

// AllSections lists all recognized design document sections. It is adjudicated
// equal to RequiredSections today, single-sourced from sharedhandlers/designs
// per the R3 E3 design-section adjudication (PR #616). Used by parsers to extract
// content from flat formats (e.g., XML-tag text).
var AllSections = shareddesigns.CanonicalSections()

// DesignInput captures the design document and task context needed by design gates.
type DesignInput struct {
	// Document is the design document as a map of section names to content.
	// Values may be nested maps (from JSON unmarshaling) or raw strings
	// (from XML-tag parsing). Gates must handle both value types.
	Document map[string]interface{}
	// TaskID is the task this design belongs to (for context).
	TaskID string
	// ProjectID scopes KB searches to the task project and is required for a full review.
	ProjectID string
}

// StructuralGate checks that a design document has the required structural
// elements: the full canonical six-section contract present, non-empty content,
// alternatives considered, and implementation phases defined. The section
// contract is single-sourced from sharedhandlers/designs per the R3 E3
// design-section adjudication (PR #616). It shares the canonical
// section-classification core (RequiredSectionFacts) with the stdio
// plan_structure/design_completeness gates; emptiness is whitespace-insensitive
// with that intentional R3 gate-unification alignment.
type StructuralGate struct{}

// NewStructuralGate creates a new StructuralGate.
func NewStructuralGate() *StructuralGate {
	return &StructuralGate{}
}

// Name returns the human-readable identifier for this gate.
func (g *StructuralGate) Name() string {
	return "StructuralGate"
}

// DeclaredCategories opts the design pipeline into coverage accounting.
// These are the four categories Check emits. Task Alignment and Constraint
// Coverage are deliberately absent: this gate does not judge them, and a
// pipeline that has opted in must not award their weight.
func (g *StructuralGate) DeclaredCategories() []string {
	return []string{"Completeness", "Depth", "Trade-off Analysis", "Actionability"}
}

// ReasonFor returns empty. StructuralGate has no data-dependent
// non-evaluation: a category it declares was judged, and a category it does
// not declare is ReasonNoGateRegistered, supplied by the pipeline.
func (g *StructuralGate) ReasonFor(string) string {
	return ""
}

// Check evaluates the design document and returns findings for any structural issues.
func (g *StructuralGate) Check(_ context.Context, input DesignInput) ([]gate.Finding, error) {
	var findings []gate.Finding
	facts := RequiredSectionFacts(input.Document)

	// 1. Required sections (Completeness): check that Document has the required keys.
	for _, fact := range facts {
		if !fact.Present {
			findings = append(findings, gate.Finding{
				Severity:       "CRITICAL",
				Category:       "Completeness",
				Message:        fmt.Sprintf("missing required section %q", fact.Section),
				Recommendation: new(fmt.Sprintf("Add a %q section to the design document", fact.Section)),
			})
		}
	}

	// 2. Section depth (Depth): each required section should have non-trivial content.
	for _, fact := range facts {
		if !fact.Present {
			continue // already reported as missing above
		}
		if fact.Empty {
			findings = append(findings, gate.Finding{
				Severity:       "HIGH",
				Category:       "Depth",
				Message:        fmt.Sprintf("section %q is empty or has no meaningful content", fact.Section),
				Recommendation: new(fmt.Sprintf("Add substantive content to the %q section", fact.Section)),
			})
		}
	}

	// 3. Alternatives considered (Trade-off Analysis): proposed_solution should
	//    contain alternatives_considered with at least one entry.
	//    Supports both structured maps (JSON input) and flat strings (XML-tag input).
	if ps, ok := input.Document["proposed_solution"]; ok {
		if !hasSubsection(ps, "alternatives_considered") {
			findings = append(findings, gate.Finding{
				Severity:       "MEDIUM",
				Category:       "Trade-off Analysis",
				Message:        "proposed_solution is missing alternatives_considered or it is empty",
				Recommendation: new("Add at least one alternative approach in proposed_solution.alternatives_considered"),
			})
		}
	}

	// 4. Implementation phases (Actionability): implementation_plan should
	//    contain phases with at least one phase.
	//    Supports both structured maps (JSON input) and flat strings (XML-tag input).
	if ip, ok := input.Document["implementation_plan"]; ok {
		if !hasSubsection(ip, "phases") {
			findings = append(findings, gate.Finding{
				Severity:       "MEDIUM",
				Category:       "Actionability",
				Message:        "implementation_plan is missing phases or it is empty",
				Recommendation: new("Add at least one phase in implementation_plan.phases"),
			})
		}
	}

	return findings, nil
}

// hasSubsection checks whether the given parent value contains a subsection
// identified by key. Supports two formats:
//   - Structured (map[string]interface{}): looks for key with non-empty []interface{} value.
//     The []interface{} assertion is intentional: json.Unmarshal into interface{} always
//     produces []interface{} for JSON arrays, and the checked subsections (alternatives_considered,
//     phases) are always arrays in the design document schema.
//   - Flat string (XML-tag format): looks for <key>...</key> with non-empty content
func hasSubsection(parent interface{}, key string) bool {
	switch v := parent.(type) {
	case map[string]interface{}:
		val, ok := v[key]
		if !ok {
			return false
		}
		list, ok := val.([]interface{})
		if !ok {
			return false
		}
		return len(list) > 0
	case string:
		open := "<" + key + ">"
		close := "</" + key + ">"
		start := strings.Index(v, open)
		end := strings.Index(v, close)
		if start < 0 || end <= start {
			return false
		}
		content := strings.TrimSpace(v[start+len(open) : end])
		return content != ""
	default:
		return false
	}
}

// Compile-time assertion that StructuralGate implements gate.Gate[DesignInput].
var _ gate.Gate[DesignInput] = (*StructuralGate)(nil)
