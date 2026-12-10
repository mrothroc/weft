package paramcontract

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Suppress materializes action-scoped properties before removing exact triples.
// It starts from full input on every run, so deleting an entry restores a field.
func Suppress(tool string, data []byte, baseline []Suppression) ([]byte, error) {
	var entries []Suppression
	for _, e := range baseline {
		if e.Tool == tool {
			entries = append(entries, e)
		}
	}
	if len(entries) == 0 {
		return data, nil
	}
	actions, err := Actions(tool, data)
	if err != nil {
		return nil, err
	}
	var root map[string]any
	if err = json.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	// Isolate shared nested objects: a suppression for action A must never
	// mutate the same property on action B.
	for action, props := range actions {
		encoded, err := json.Marshal(props)
		if err != nil {
			return nil, err
		}
		var copied map[string]any
		if err = json.Unmarshal(encoded, &copied); err != nil {
			return nil, err
		}
		actions[action] = copied
	}
	containers := map[string]map[string]any{}
	variants, branched := root["oneOf"].([]any)
	if branched {
		// This walks GENERATED schemas, so a shape mismatch means the generator
		// changed, not that a user supplied bad input. Report which assumption
		// broke; a panic here would surface as an unattributable test crash.
		original, ok := root["properties"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("suppress %s: root properties is %T, want object", tool, root["properties"])
		}
		root["properties"] = map[string]any{"action": original["action"]}
		// The complete object lives in each branch, where additionalProperties can
		// now enforce the actual per-action surface instead of the former union.
		delete(root, "additionalProperties")
		for i, raw := range variants {
			branch, ok := raw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("suppress %s: oneOf[%d] is %T, want object", tool, i, raw)
			}
			props, ok := branch["properties"].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("suppress %s: oneOf[%d] properties is %T, want object", tool, i, branch["properties"])
			}
			actionProp, ok := props["action"].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("suppress %s: oneOf[%d] has no action property object", tool, i)
			}
			action, ok := actionProp["const"].(string)
			if !ok {
				return nil, fmt.Errorf("suppress %s: oneOf[%d] action const is %T, want string", tool, i, actionProp["const"])
			}
			branch["properties"] = actions[action]
			branch["additionalProperties"] = false
			containers[action] = branch
		}
	} else {
		root["properties"] = actions[tool]
		containers[tool] = root
	}
	seen := map[string]bool{}
	for _, e := range entries {
		key := e.Action + "." + e.Parameter
		if e.TaskID == "" || seen[key] {
			return nil, fmt.Errorf("invalid baseline entry %s.%s: missing task or duplicate", tool, key)
		}
		seen[key] = true
		if e.Parameter == "action" || !removeParameter(containers[e.Action], strings.Split(e.Parameter, ".")) {
			return nil, fmt.Errorf("baseline %s.%s absent from full definition or removes routing action", tool, key)
		}
	}
	return json.MarshalIndent(root, "", "  ")
}

// Prune empty containers as their last declared leaf disappears, and remove
// corresponding required entries so suppression never creates an impossible schema.
func removeParameter(node map[string]any, path []string) bool {
	props, _ := node["properties"].(map[string]any)
	raw, ok := props[path[0]]
	if !ok {
		return false
	}
	if len(path) > 1 {
		child, _ := raw.(map[string]any)
		if !removeParameter(child, path[1:]) {
			return false
		}
		nested, _ := child["properties"].(map[string]any)
		if len(nested) > 0 {
			return true
		}
	}
	delete(props, path[0])
	if required, ok := node["required"].([]any); ok {
		kept := make([]any, 0, len(required))
		for _, name := range required {
			if name != path[0] {
				kept = append(kept, name)
			}
		}
		node["required"] = kept
	}
	return true
}
