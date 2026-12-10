package paramcontract

import (
	"encoding/json"
	"fmt"
	"sort"
)

// Actions includes shared root properties for every action, and treats a
// single-operation schema (export/import) as the operation named by its tool.
func Actions(tool string, data []byte) (map[string]map[string]any, error) {
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	base, _ := root["properties"].(map[string]any)
	out := map[string]map[string]any{}
	variants, ok := root["oneOf"].([]any)
	if !ok {
		out[tool] = base
		return out, nil
	}
	for _, raw := range variants {
		branch, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s malformed branch", tool)
		}
		props, _ := branch["properties"].(map[string]any)
		a, _ := props["action"].(map[string]any)
		action, _ := a["const"].(string)
		if action == "" {
			return nil, fmt.Errorf("%s branch has no action const", tool)
		}
		if _, ok := out[action]; ok {
			return nil, fmt.Errorf("%s duplicate action %s", tool, action)
		}
		merged := map[string]any{}
		for k, v := range base {
			merged[k] = v
		}
		for k, v := range props {
			merged[k] = v
		}
		out[action] = merged
	}
	return out, nil
}

// Paths derives the universe recursively, including nested object leaves.
func Paths(props map[string]any) []string {
	var out []string
	for name, raw := range props {
		node, _ := raw.(map[string]any)
		nested, _ := node["properties"].(map[string]any)
		if len(nested) > 0 {
			for _, p := range Paths(nested) {
				out = append(out, name+"."+p)
			}
		} else {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}
