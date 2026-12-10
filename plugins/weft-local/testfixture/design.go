package testfixture

import (
	"encoding/json"
	"strings"

	"wefthq.dev/weft/sdlc-contract/toolvocab"
)

// DesignInput attaches the sections of a stored-document fixture to a tool call.
func DesignInput(args map[string]any, document string) map[string]any {
	for name, body := range designSections(document) {
		args[name] = body
	}
	return args
}

// DesignFlags adds section flags for a stored-document fixture.
func DesignFlags(args []string, document string) []string {
	sections := designSections(document)
	for _, name := range toolvocab.DesignSections() {
		if section, ok := sections[name]; ok {
			args = append(args, "--"+strings.ReplaceAll(name, "_", "-"), section)
		}
	}
	return args
}

// CanonicalDesign renders the expected persisted form of a source fixture.
func CanonicalDesign(document string) string {
	sections := designSections(document)
	var blocks []string
	for _, name := range toolvocab.DesignSections() {
		if body := strings.TrimSpace(sections[name]); body != "" {
			blocks = append(blocks, "<"+name+">\n"+body+"\n</"+name+">")
		}
	}
	return strings.Join(blocks, "\n\n")
}

func designSections(document string) map[string]string {
	sections := map[string]string{}
	var structured map[string]json.RawMessage
	if json.Unmarshal([]byte(document), &structured) == nil {
		for _, name := range toolvocab.DesignSections() {
			if raw, ok := structured[name]; ok {
				sections[name] = fixtureSectionText(raw)
			}
		}
		return sections
	}
	for _, name := range toolvocab.DesignSections() {
		if _, tail, ok := strings.Cut(document, "<"+name+">"); ok {
			if body, _, ok := strings.Cut(tail, "</"+name+">"); ok {
				sections[name] = body
			}
		}
	}
	if len(sections) == 0 && document != "" {
		sections["problem_analysis"] = document
	}
	return sections
}

// Structured review fixtures used nested objects. Preserve the two structural
// subsections as tags when exercising the string-valued tool fields.
func fixtureSectionText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return string(raw)
	}
	text = string(raw)
	for _, name := range []string{"alternatives_considered", "phases"} {
		if child, ok := fields[name]; ok && string(child) != "null" && string(child) != "[]" && string(child) != `""` {
			text += "\n<" + name + ">" + string(child) + "</" + name + ">"
		}
	}
	return text
}
