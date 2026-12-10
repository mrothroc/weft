package skillmetadata

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

func jsonLiteral(value string) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

func runeOffset(line string, column int) int {
	for index := range line {
		if column == 0 {
			return index
		}
		column--
	}
	return len(line)
}

func nodeOffset(data []byte, node *yaml.Node) (int, error) {
	start := 0
	for line := 1; line < node.Line; line++ {
		next := bytes.IndexByte(data[start:], '\n')
		if next < 0 {
			return 0, fmt.Errorf("node position outside manifest")
		}
		start += next + 1
	}
	end := bytes.IndexByte(data[start:], '\n')
	if end < 0 {
		end = len(data) - start
	}
	return start + runeOffset(string(data[start:start+end]), node.Column-1), nil
}

func jsonStringEnd(data []byte, node *yaml.Node) (int, int, error) {
	start, err := nodeOffset(data, node)
	if err != nil {
		return 0, 0, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data[start:]))
	var value string
	if err := decoder.Decode(&value); err != nil {
		return 0, 0, err
	}
	return start, start + int(decoder.InputOffset()), nil
}

// JSON node positions identify only the declared description string literals.
// Replacing those spans leaves every other byte, including whitespace, intact.
func renderJSON(data []byte, list *yaml.Node, skills []Skill) ([]byte, error) {
	if !json.Valid(data) {
		return nil, policy("manifest is not valid JSON")
	}
	var edits []edit
	for i, entry := range list.Content {
		literal, err := jsonLiteral(skills[i].Expected)
		if err != nil {
			return nil, err
		}
		desc := field(entry, "description")
		if desc != nil {
			start, end, err := jsonStringEnd(data, desc)
			if err != nil {
				return nil, err
			}
			edits = append(edits, edit{start, end, string(literal)})
			continue
		}
		// Insert after path without replacing its existing comma or whitespace.
		_, end, err := jsonStringEnd(data, field(entry, "path"))
		if err != nil {
			return nil, err
		}
		edits = append(edits, edit{end, end, `, "description": ` + string(literal)})
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].start > edits[j].start })
	out := append([]byte(nil), data...)
	for _, change := range edits {
		replacement := append([]byte(nil), out[:change.start]...)
		replacement = append(replacement, change.text...)
		out = append(replacement, out[change.end:]...)
	}
	return out, nil
}

// Fold normal single-space prose; quote exceptional whitespace so the decoded
// value stays exact rather than normalizing author-owned frontmatter text.
func yamlValue(value string, indent int, suffix string, quoted []byte) string {
	if strings.Join(strings.Fields(value), " ") != value || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return string(quoted) + suffix + "\n"
	}
	words := strings.Split(value, " ")
	padding := strings.Repeat(" ", indent+2)
	var out strings.Builder
	out.WriteString(">-" + suffix + "\n")
	line := padding
	for _, word := range words {
		if line != padding && len([]rune(line))+1+len([]rune(word)) > 88 {
			out.WriteString(line + "\n")
			line = padding
		}
		if line != padding {
			line += " "
		}
		line += word
	}
	out.WriteString(line + "\n")
	return out.String()
}
