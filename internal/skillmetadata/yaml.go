package skillmetadata

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

type edit struct {
	start, end int
	text       string
}

const generatedNotice = "# Skill descriptions generated from source frontmatter; run make generate."

func renderYAML(data []byte, node, list *yaml.Node, skills []Skill) ([]byte, error) {
	lines := strings.SplitAfter(string(data), "\n")
	var edits []edit
	for i, entry := range list.Content {
		if entry.Style&yaml.FlowStyle != 0 {
			return nil, policy("unsupported flow skill layout")
		}
		desc := field(entry, "description")
		encoded, err := jsonLiteral(skills[i].Expected)
		if err != nil {
			return nil, err
		}
		if desc == nil {
			path := field(entry, "path")
			if path.Style != 0 || strings.Contains(path.Value, "\n") {
				return nil, fmt.Errorf("unsupported path layout for %s", skills[i].ID)
			}
			edits = append(edits, edit{path.Line, path.Line, strings.Repeat(" ", mappingKey(entry, "path").Column-1) + "description: " + strings.ReplaceAll(yamlValue(skills[i].Expected, mappingKey(entry, "path").Column-1, "", encoded), "\n", lineNewline(lines[path.Line-1]))})
			continue
		}
		key := mappingKey(entry, "description")
		start, stop := key.Line-1, key.Line
		// Only field-local block or inline scalars are rewritten. Multiline quoted
		// and plain values are refused rather than risking unrelated metadata.
		if desc.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			for stop < len(lines) {
				line := strings.TrimRight(lines[stop], "\r\n")
				if strings.TrimSpace(line) == "" {
					stop++
					continue
				}
				indent := len(line) - len(strings.TrimLeft(line, " "))
				if indent < key.Column {
					break
				}
				stop++
			}
			for stop > key.Line && strings.TrimSpace(lines[stop-1]) == "" {
				stop--
			}
		} else if desc.Line != key.Line || strings.Count(lines[start], "description:") != 1 {
			return nil, fmt.Errorf("unsupported description layout for %s", skills[i].ID)
		} else {
			if stop < len(lines) {
				next := strings.TrimRight(lines[stop], "\r\n")
				if strings.TrimSpace(next) != "" && !strings.HasPrefix(strings.TrimSpace(next), "#") && len(next)-len(strings.TrimLeft(next, " ")) > key.Column-1 {
					return nil, policy("unsupported multiline description for %s", skills[i].ID)
				}
			}
			// Verify the scalar occupies one physical line before replacing it.
			if _, err := document([]byte(lines[start])); err != nil {
				return nil, fmt.Errorf("unsupported multiline description for %s", skills[i].ID)
			}
		}
		line := strings.TrimRight(lines[start], "\r\n")
		valueStart := runeOffset(line, desc.Column-1)
		prefix := line[:valueStart]
		valueEnd := len(strings.TrimRight(line, " \t"))
		if desc.LineComment != "" {
			comment := strings.LastIndex(line, desc.LineComment)
			valueEnd = len(strings.TrimRight(line[:comment], " \t"))
		}
		if desc.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			valueEnd = valueStart
			for valueEnd < len(line) && !strings.ContainsRune(" \t", rune(line[valueEnd])) {
				valueEnd++
			}
		}
		suffix := line[valueEnd:]
		edits = append(edits, edit{start, stop, prefix + strings.ReplaceAll(yamlValue(skills[i].Expected, key.Column-1, suffix, encoded), "\n", lineNewline(lines[start]))})
	}
	bundle := field(node, "bundle")
	var skillsKey *yaml.Node
	for i := 0; i < len(bundle.Content); i += 2 {
		if bundle.Content[i].Value == "skills" {
			skillsKey = bundle.Content[i]
			break
		}
	}
	if !strings.Contains(string(data), generatedNotice) {
		edits = append(edits, edit{skillsKey.Line - 1, skillsKey.Line - 1, strings.Repeat(" ", skillsKey.Column-1) + generatedNotice + lineNewline(lines[skillsKey.Line-1])})
	}
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].start > edits[j].start })
	for _, change := range edits {
		lines = append(append(append([]string{}, lines[:change.start]...), change.text), lines[change.end:]...)
	}
	return []byte(strings.Join(lines, "")), nil
}

func mappingKey(entry *yaml.Node, name string) *yaml.Node {
	for i := 0; i < len(entry.Content); i += 2 {
		if entry.Content[i].Value == name {
			return entry.Content[i]
		}
	}
	return nil
}

func lineNewline(line string) string {
	if strings.HasSuffix(line, "\r\n") {
		return "\r\n"
	}
	return "\n"
}
