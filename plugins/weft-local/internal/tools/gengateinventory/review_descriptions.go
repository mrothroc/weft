package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

func syncReviewDescriptions(manifest []byte, schemaDir string) ([]byte, error) {
	descriptions := make(map[string]string, 2)
	for _, tool := range []string{"code", "releases"} {
		path := filepath.Join(schemaDir, tool+".json")
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var schema struct {
			Description string `json:"description"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			return nil, fmt.Errorf("read review description from %s: %w", path, err)
		}
		if strings.TrimSpace(schema.Description) == "" {
			return nil, fmt.Errorf("%s lacks its canonical tool description", path)
		}
		descriptions[tool] = schema.Description
	}

	var document yaml.Node
	if err := yaml.Unmarshal(manifest, &document); err != nil {
		return nil, err
	}
	if len(document.Content) != 1 {
		return nil, fmt.Errorf("expected a local plugin manifest")
	}
	root := document.Content[0]
	lines := strings.Split(string(manifest), "\n")
	for _, list := range []*yaml.Node{
		mappingValue(root, "tools"),
		mappingValue(mappingValue(root, "bundle"), "tools"),
	} {
		if list == nil || list.Kind != yaml.SequenceNode {
			return nil, fmt.Errorf("manifest must declare tools and bundle.tools")
		}
		seen := make(map[string]bool)
		for _, entry := range list.Content {
			name := mappingValue(entry, "name")
			if name == nil || descriptions[name.Value] == "" {
				continue
			}
			if seen[name.Value] {
				return nil, fmt.Errorf("duplicate manifest entry for %s", name.Value)
			}
			seen[name.Value] = true
			description := mappingValue(entry, "description")
			if description == nil || description.Style != yaml.DoubleQuotedStyle {
				return nil, fmt.Errorf("expected a quoted manifest description for %s", name.Value)
			}
			line := lines[description.Line-1]
			prefix := line[:len(line)-len(strings.TrimLeft(line, " "))]
			if !strings.HasPrefix(line[len(prefix):], "description: ") {
				return nil, fmt.Errorf("expected a standalone manifest description for %s", name.Value)
			}
			// Patch the selected scalar only so other manifest formatting and
			// generated regions retain their original bytes.
			encoded, err := json.Marshal(descriptions[name.Value])
			if err != nil {
				return nil, err
			}
			lines[description.Line-1] = prefix + "description: " + string(encoded)
			if description.LineComment != "" {
				lines[description.Line-1] += " " + description.LineComment
			}
		}
		if len(seen) != len(descriptions) {
			return nil, fmt.Errorf("manifest is missing a code or releases tool description")
		}
	}
	return []byte(strings.Join(lines, "\n")), nil
}

func mappingValue(node *yaml.Node, key string) *yaml.Node {
	if node != nil && node.Kind == yaml.MappingNode {
		for i := 0; i < len(node.Content); i += 2 {
			if node.Content[i].Value == key {
				return node.Content[i+1]
			}
		}
	}
	return nil
}
