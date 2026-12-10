package mcp

import (
	"fmt"
	"sort"
)

type pluginActionView struct {
	name         string
	root, branch map[string]any
	path         string
}

func pluginActionViews(schema map[string]any) ([]pluginActionView, error) {
	props, _ := schema["properties"].(map[string]any)
	selector, hasSelector := props["action"]
	if !hasSelector && !hasBranchActionSelector(schema) {
		return nil, nil
	}
	dispatch, err := actionDispatchKey(schema)
	if err != nil {
		return nil, err
	}
	if !hasSelector && dispatch == "" {
		return nil, nil
	}
	var names []string
	if hasSelector {
		prop, ok := selector.(map[string]any)
		if !ok {
			return nil, &SchemaRenderError{Path: "/properties/action", Reason: "selector must be an object"}
		}
		names, err = declaredActionNames(prop, "/properties/action")
		if err != nil {
			return nil, err
		}
	}
	if dispatch == "" {
		if len(names) == 0 {
			return nil, &SchemaRenderError{Path: "/properties/action", Reason: "selector yields zero actions"}
		}
		views := make([]pluginActionView, 0, len(names))
		for _, name := range names {
			views = append(views, pluginActionView{name: name, root: schema})
		}
		return views, nil
	}
	return discriminatedActionViews(schema, dispatch, names)
}

func actionDispatchKey(schema map[string]any) (string, error) {
	found := ""
	for _, key := range []string{"oneOf", "anyOf"} {
		raw, exists := schema[key]
		if !exists {
			continue
		}
		branches, ok := raw.([]any)
		if !ok || len(branches) == 0 {
			return "", &SchemaRenderError{Path: "/" + key, Reason: "expected nonempty branch array"}
		}
		dispatch := false
		for _, raw := range branches {
			branch, ok := raw.(map[string]any)
			if !ok {
				dispatch = true
				continue
			}
			if _, exists := branch["properties"]; exists {
				dispatch = true
			}
		}
		if !dispatch {
			continue
		}
		if found != "" {
			return "", &SchemaRenderError{Path: "/" + key, Reason: "ambiguous action dispatch combinators"}
		}
		found = key
	}
	return found, nil
}

func discriminatedActionViews(schema map[string]any, key string, names []string) ([]pluginActionView, error) {
	root := make(map[string]any, len(schema))
	for k, v := range schema {
		if k != key {
			root[k] = v
		}
	}
	seen := map[string]bool{}
	var views []pluginActionView
	for i, raw := range schema[key].([]any) {
		path := fmt.Sprintf("/%s/%d", key, i)
		branch, ok := raw.(map[string]any)
		if !ok {
			return nil, &SchemaRenderError{Path: path, Reason: "branch must be an object"}
		}
		props, _ := branch["properties"].(map[string]any)
		name, ok := schemaActionName(props)
		if !ok {
			return nil, &SchemaRenderError{Path: path + "/properties/action", Reason: "branch must select exactly one nonempty action"}
		}
		if seen[name] {
			return nil, &SchemaRenderError{Action: name, Path: path, Reason: "duplicate action branch"}
		}
		seen[name] = true
		views = append(views, pluginActionView{name: name, root: root, branch: branch, path: path})
	}
	if len(names) > 0 {
		if len(names) != len(seen) {
			return nil, &SchemaRenderError{Path: "/" + key, Reason: "branches do not cover declared action set"}
		}
		for _, name := range names {
			if !seen[name] {
				return nil, &SchemaRenderError{Action: name, Path: "/" + key, Reason: "missing declared action branch"}
			}
		}
	}
	if len(views) == 0 {
		return nil, &SchemaRenderError{Path: "/" + key, Reason: "schema yields zero actions"}
	}
	sort.Slice(views, func(i, j int) bool { return views[i].name < views[j].name })
	return views, nil
}

func schemaActionName(properties map[string]any) (string, bool) {
	prop, ok := properties["action"].(map[string]any)
	if !ok {
		return "", false
	}
	names, err := declaredActionNames(prop, "")
	return firstActionName(names), err == nil && len(names) == 1
}

func firstActionName(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

func declaredActionNames(prop map[string]any, path string) ([]string, error) {
	if types, err := declaredFieldTypes(prop, path); err != nil {
		return nil, err
	} else if types != nil && !types["string"] {
		return nil, &SchemaRenderError{Path: path + "/type", Reason: "action selector must admit strings"}
	}
	var names []string
	if raw, exists := prop["enum"]; exists {
		var err error
		names, err = schemaNames(raw)
		if err != nil || len(names) == 0 {
			return nil, &SchemaRenderError{Path: path + "/enum", Reason: "expected nonempty string enum"}
		}
	}
	if raw, exists := prop["const"]; exists {
		name, ok := raw.(string)
		if !ok || name == "" {
			return nil, &SchemaRenderError{Path: path + "/const", Reason: "expected nonempty action string"}
		}
		if len(names) > 0 {
			found := false
			for _, value := range names {
				found = found || value == name
			}
			if !found {
				return nil, &SchemaRenderError{Path: path + "/const", Reason: "action const conflicts with enum"}
			}
		}
		names = []string{name}
	}
	seen := map[string]bool{}
	for _, name := range names {
		if name == "" || seen[name] {
			return nil, &SchemaRenderError{Path: path, Reason: "empty or duplicate action name"}
		}
		seen[name] = true
	}
	return names, nil
}

func schemaNames(raw any) ([]string, error) {
	if names, ok := raw.([]string); ok {
		return append([]string(nil), names...), nil
	}
	values, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("expected string array")
	}
	names := make([]string, 0, len(values))
	for _, raw := range values {
		name, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("expected string array")
		}
		names = append(names, name)
	}
	return names, nil
}

// schemaPropertyBranches visits supported conjunctive and alternative fragments.
// Flattening exposes their property union; descriptions retain their constraints.
func schemaPropertyBranches(schema map[string]any, depth int) []map[string]any {
	if depth > 32 {
		return nil
	}
	var out []map[string]any
	for _, key := range []string{"oneOf", "anyOf", "allOf"} {
		branches, _ := schema[key].([]any)
		for _, raw := range branches {
			if branch, ok := raw.(map[string]any); ok {
				out = append(out, branch)
				out = append(out, schemaPropertyBranches(branch, depth+1)...)
			}
		}
	}
	return out
}

func hasBranchActionSelector(schema map[string]any) bool {
	for _, key := range []string{"oneOf", "anyOf"} {
		branches, _ := schema[key].([]any)
		for _, raw := range branches {
			branch, _ := raw.(map[string]any)
			props, _ := branch["properties"].(map[string]any)
			if _, exists := props["action"]; exists {
				return true
			}
		}
	}
	return false
}
