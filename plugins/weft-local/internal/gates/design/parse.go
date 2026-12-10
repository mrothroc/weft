package design

import (
	"encoding/json"
	"strings"
)

// ParseSections converts raw design document content into the section map
// consumed by StructuralGate. The function accepts both formats produced by
// existing design-creation paths:
//
//  1. JSON-encoded payload. Some upstream producers (cloud review
//     services, agent-generated structured output) marshal the parsed
//     design_document into a JSON string before returning it as
//     content. Example:
//     {"problem_analysis":"...","proposed_solution":{...}, ...}
//     If the JSON object contains any of AllSections as keys, those keys
//     are returned directly. Nested objects are preserved (the structural
//     gate's hasSubsection check expects map[string]interface{} for the
//     alternatives_considered/phases probes).
//
//  2. XML-tag-delimited content (local create path). Example:
//     <problem_analysis>...</problem_analysis><proposed_solution>...</proposed_solution>
//     The XML-tag content for each known section becomes a string value
//     keyed by the section name.
//
// If neither format yields any recognized sections, an empty map is returned
// (StructuralGate emits the missing-section findings, which is the correct
// signal for genuinely empty/malformed content).
func ParseSections(content string) map[string]interface{} {
	if sections, ok := parseSectionsAsJSON(content); ok {
		return sections
	}
	return parseSectionsAsXML(content)
}

// parseSectionsAsJSON tries to interpret content as a JSON object whose
// top-level keys (or design_document subobject keys) match AllSections.
// Returns (sections, true) on a successful match. Returns (_, false) if
// the content is not JSON, not an object, or contains none of the known
// section keys (in which case the caller should fall back to XML parsing).
func parseSectionsAsJSON(content string) (map[string]interface{}, bool) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" || trimmed[0] != '{' {
		return nil, false
	}

	var raw map[string]interface{}
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return nil, false
	}

	// If the payload wraps the document under "design_document", unwrap it.
	if doc, ok := raw["design_document"].(map[string]interface{}); ok {
		raw = doc
	}

	sections := map[string]interface{}{}
	for _, key := range AllSections {
		if val, ok := raw[key]; ok {
			sections[key] = val
		}
	}
	if len(sections) == 0 {
		return nil, false
	}
	return sections, true
}

// parseSectionsAsXML extracts <section>...</section> tag pairs for each name
// in AllSections. The trimmed inner content becomes the section value.
func parseSectionsAsXML(content string) map[string]interface{} {
	sections := map[string]interface{}{}
	for _, tag := range AllSections {
		open := "<" + tag + ">"
		close := "</" + tag + ">"
		start := strings.Index(content, open)
		end := strings.Index(content, close)
		if start >= 0 && end > start {
			sections[tag] = content[start+len(open) : end]
		}
	}
	return sections
}
