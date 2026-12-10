package plugin

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

const ToolArgumentPaths = "x-weft-argument-paths"

// ValidateToolArgumentPaths checks the shape and action coverage of an opt-in
// tool argument contract during catalog admission.
func ValidateToolArgumentPaths(schema map[string]any, actions []string) error {
	raw, exists := schema[ToolArgumentPaths]
	if !exists {
		return nil
	}
	policy, ok := raw.(map[string]any)
	if !ok || len(policy) == 0 || len(actions) != len(policy) {
		return fmt.Errorf("%s must cover each tool action", ToolArgumentPaths)
	}
	for _, action := range actions {
		if _, err := actionArgumentTree(policy, action); err != nil {
			return err
		}
	}
	return nil
}

// RefuseUnknownToolArguments enforces an opted-in provider's declared argument
// paths on the assembled request, before it leaves the host.
func RefuseUnknownToolArguments(schema, args map[string]any) error {
	raw, exists := schema[ToolArgumentPaths]
	if !exists {
		return nil
	}
	policy, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("%s must be an object", ToolArgumentPaths)
	}
	action, _ := args["action"].(string)
	tree, err := actionArgumentTree(policy, action)
	if err != nil {
		return err
	}
	return tree.check(args, "")
}

type argumentTree map[string]argumentTree

func actionArgumentTree(policy map[string]any, action string) (argumentTree, error) {
	paths, ok := policy[action].([]any)
	if !ok || len(paths) == 0 {
		return nil, fmt.Errorf("action %q has no declared argument paths", action)
	}
	tree := argumentTree{}
	for _, raw := range paths {
		path, ok := raw.(string)
		if !ok || !tree.insert(strings.Split(path, ".")) {
			return nil, fmt.Errorf("action %q has invalid or overlapping argument path %q", action, raw)
		}
	}
	if child, ok := tree["action"]; !ok || child != nil {
		return nil, fmt.Errorf("action %q must declare the action argument", action)
	}
	return tree, nil
}

func (tree argumentTree) insert(path []string) bool {
	for i, segment := range path {
		if segment == "" {
			return false
		}
		child, exists := tree[segment]
		if i == len(path)-1 {
			if exists {
				return false
			}
			tree[segment] = nil
			return true
		}
		if !exists {
			child = argumentTree{}
			tree[segment] = child
		}
		if child == nil {
			return false
		}
		tree = child
	}
	return false
}

func (tree argumentTree) check(args map[string]any, prefix string) error {
	for _, key := range slices.Sorted(maps.Keys(args)) {
		subtree, ok := tree[key]
		if !ok {
			return fmt.Errorf("parameter %q is not consumed by this action; remove it", prefix+key)
		}
		if subtree == nil || args[key] == nil {
			continue
		}
		obj, ok := args[key].(map[string]any)
		if !ok {
			return fmt.Errorf("parameter %q must be an object", prefix+key)
		}
		if err := subtree.check(obj, prefix+key+"."); err != nil {
			return err
		}
	}
	return nil
}
