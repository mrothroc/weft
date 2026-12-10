package design

import (
	"testing"
)

func TestParseSections_XML(t *testing.T) {
	content := `
<problem_analysis>
the problem
</problem_analysis>
<proposed_solution>
the solution
</proposed_solution>
<implementation_plan>
the plan
</implementation_plan>
<technical_decisions>
the decisions
</technical_decisions>
<testing_strategy>
the tests
</testing_strategy>
<risk_assessment>
the risks
</risk_assessment>
`
	sections := ParseSections(content)

	for _, key := range RequiredSections {
		val, ok := sections[key]
		if !ok {
			t.Errorf("XML parse: missing section %q", key)
			continue
		}
		if s, ok := val.(string); !ok || s == "" {
			t.Errorf("XML parse: section %q has empty/non-string content (%T)", key, val)
		}
	}
}

func TestParseSections_JSON_TopLevelKeys(t *testing.T) {
	// This is the JSON-encoded payload shape (e.g., agent-generated structured output):
	// normalizeDesignObject json.Marshal-encodes the parsed design_document
	// and stuffs it back into the "content" field as a JSON string.
	content := `{
		"problem_analysis": "the problem",
		"proposed_solution": "the solution",
		"implementation_plan": "the plan",
		"technical_decisions": "decisions",
		"testing_strategy": "tests",
		"risk_assessment": "risks"
	}`
	sections := ParseSections(content)

	for _, key := range RequiredSections {
		if _, ok := sections[key]; !ok {
			t.Errorf("JSON parse: missing required section %q in result", key)
		}
	}
	if got := sections["technical_decisions"]; got != "decisions" {
		t.Errorf("optional section technical_decisions = %v, want %q", got, "decisions")
	}
}

func TestParseSections_JSON_NestedDesignDocument(t *testing.T) {
	// Some BFF variants wrap the document under "design_document".
	content := `{
		"design_document": {
			"problem_analysis": "p",
			"proposed_solution": "s",
			"implementation_plan": "i",
			"technical_decisions": "d",
			"testing_strategy": "t",
			"risk_assessment": "r"
		}
	}`
	sections := ParseSections(content)

	for _, key := range RequiredSections {
		if _, ok := sections[key]; !ok {
			t.Errorf("nested design_document: missing required section %q", key)
		}
	}
}

func TestParseSections_JSON_PreservesNestedStructures(t *testing.T) {
	// Production design content includes nested objects/arrays for
	// alternatives_considered and phases. ParseSections must preserve
	// these as map[string]interface{} / []interface{} so StructuralGate's
	// hasSubsection probes work.
	content := `{
		"problem_analysis": "p",
		"proposed_solution": {
			"approach": "a",
			"alternatives_considered": [{"name":"alt-1","reason_rejected":"too slow"}]
		},
		"implementation_plan": {
			"phases": [{"name":"phase-1","description":"setup"}]
		}
	}`
	sections := ParseSections(content)

	ps, ok := sections["proposed_solution"].(map[string]interface{})
	if !ok {
		t.Fatalf("proposed_solution is %T, want map[string]interface{}", sections["proposed_solution"])
	}
	alts, ok := ps["alternatives_considered"].([]interface{})
	if !ok {
		t.Fatalf("alternatives_considered is %T, want []interface{}", ps["alternatives_considered"])
	}
	if len(alts) == 0 {
		t.Errorf("alternatives_considered is empty")
	}
}

func TestParseSections_FallbackToXMLOnUnknownJSON(t *testing.T) {
	// Valid JSON but no recognized section keys → fall back to XML scan
	// (which will also yield nothing here, but the JSON parse should not
	// short-circuit with an empty map and prevent the fallback from running).
	content := `{"unrelated":"ignored"}`
	sections := ParseSections(content)
	if len(sections) != 0 {
		t.Errorf("expected empty result for unrelated JSON, got %v", sections)
	}

	// JSON-shaped string that contains XML-ish markers should still pass via
	// the XML fallback. (The JSON branch is keyed on a leading '{', so this
	// payload starts with '<' and skips the JSON branch entirely.)
	xml := "<problem_analysis>p</problem_analysis>"
	got := ParseSections(xml)
	if got["problem_analysis"] != "p" {
		t.Errorf("XML fallback failed: got %v", got)
	}
}

func TestParseSections_EmptyContent(t *testing.T) {
	if got := ParseSections(""); len(got) != 0 {
		t.Errorf("empty content should yield empty map, got %v", got)
	}
	if got := ParseSections("   "); len(got) != 0 {
		t.Errorf("whitespace content should yield empty map, got %v", got)
	}
}

func TestParseSections_MalformedJSONFallsBackToXML(t *testing.T) {
	// Looks like JSON (leading '{') but is malformed. Should not panic;
	// should fall through to XML scan and yield an empty map for content
	// without XML tags.
	content := "{not valid json"
	if got := ParseSections(content); len(got) != 0 {
		t.Errorf("malformed JSON should yield empty map (no XML tags), got %v", got)
	}
}

func TestStructuralGate_AcceptsJSONEncodedContent(t *testing.T) {
	// Reproduces the production bug: BFF returns content as a JSON string;
	// after ParseSections + StructuralGate runs, no completeness findings
	// should be emitted (assuming all required sections are present and
	// non-empty).
	content := `{
		"problem_analysis": "p",
		"proposed_solution": {
			"approach": "a",
			"alternatives_considered": [{"name":"alt-1"}]
		},
		"implementation_plan": {
			"phases": [{"name":"phase-1"}]
		},
		"technical_decisions": "technical decisions are documented",
		"testing_strategy": "unit and integration tests are planned",
		"risk_assessment": "rollout and operational risks are documented"
	}`

	gate := NewStructuralGate()
	findings, err := gate.Check(t.Context(), DesignInput{
		Document: ParseSections(content),
		TaskID:   "t-json",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, f := range findings {
		if f.Severity == "CRITICAL" {
			t.Errorf("expected no CRITICAL findings on complete JSON document, got %s/%s: %s",
				f.Severity, f.Category, f.Message)
		}
	}
}
