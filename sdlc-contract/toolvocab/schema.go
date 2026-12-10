package toolvocab

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
)

type schema struct {
	Type       any                 `json:"type"`
	Const      string              `json:"const"`
	Properties map[string]*schema  `json:"properties"`
	Required   []string            `json:"required"`
	Aliases    []string            `json:"x-weft-cli-aliases"`
	Paths      map[string][]string `json:"x-weft-argument-paths"`
	OneOf      []*schema           `json:"oneOf"`
	AnyOf      []*schema           `json:"anyOf"`
	AllOf      []*schema           `json:"allOf"`
	Items      json.RawMessage     `json:"items"`
}

// CheckSchemas compares real provider schemas with the vocabulary. Full
// generator inputs omit derived argument paths. Shipped schemas require them.
func CheckSchemas(provider Provider, source fs.FS, shipped bool) error {
	if err := CheckGeneratedVocabulary(); err != nil {
		return err
	}
	entries, err := fs.ReadDir(source, ".")
	if err != nil {
		return err
	}
	if provider != Local && provider != Hosted {
		return fmt.Errorf("unknown provider %q", provider)
	}
	tools := map[string]map[string]*schema{}
	var problems []error
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(strings.TrimSuffix(entry.Name(), ".json"), ".schema")
		raw, err := fs.ReadFile(source, entry.Name())
		if err != nil {
			return err
		}
		var doc schema
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("%s: %w", entry.Name(), err)
		}
		if _, ok := tools[name]; ok {
			return fmt.Errorf("%s: duplicate schema for %s", provider, name)
		}
		actions, err := actionSchemas(name, &doc)
		if err != nil {
			return err
		}
		tools[name] = actions
		// Sweep the complete document even when a property is outside a
		// recognized action branch.
		if err := scanRetired(provider, name, name, "", &doc); err != nil {
			problems = append(problems, err)
		}
		if shipped && ChecksArgumentPaths(name) {
			problems = append(problems, checkArgumentPaths(provider, name, &doc, actions))
		}
	}
	for _, row := range Rows() {
		action := tools[row.Tool][row.Action]
		if action == nil {
			problems = append(problems, fmt.Errorf("%s %s.%s: missing schema action", provider, row.Tool, row.Action))
			continue
		}
		if row.Path == "" {
			continue
		}
		parent, field := lookupProperty(action, row.Path)
		label := fmt.Sprintf("%s %s.%s %s", provider, row.Tool, row.Action, row.Path)
		switch {
		case provider == Hosted && row.LocalOnly != "":
			if field != nil {
				problems = append(problems, fmt.Errorf("%s: stale allowance: %s", label, row.LocalOnly))
			}
		case field == nil:
			problems = append(problems, fmt.Errorf("%s: missing canonical property", label))
		case row.Type != "" && field.Type != row.Type:
			problems = append(problems, fmt.Errorf("%s: expected type %s, got %v", label, row.Type, field.Type))
		case row.Required && !slices.Contains(parent.Required, row.Path):
			problems = append(problems, fmt.Errorf("%s: canonical property must be required", label))
		}
	}
	return errors.Join(problems...)
}

func lookupProperty(root *schema, path string) (parent, field *schema) {
	field = root
	for _, name := range strings.Split(path, ".") {
		parent, field = field, field.Properties[name]
		if field == nil {
			break
		}
	}
	return parent, field
}

func actionSchemas(tool string, doc *schema) (map[string]*schema, error) {
	if len(doc.OneOf) == 0 {
		return map[string]*schema{tool: doc}, nil
	}
	out := map[string]*schema{}
	for _, branch := range doc.OneOf {
		if branch == nil {
			return nil, fmt.Errorf("%s: missing action branch", tool)
		}
		action := branch.Properties["action"]
		if action == nil || action.Const == "" || out[action.Const] != nil {
			return nil, fmt.Errorf("%s: missing or duplicate action discriminator", tool)
		}
		props := make(map[string]*schema)
		maps.Copy(props, doc.Properties)
		maps.Copy(props, branch.Properties)
		out[action.Const] = &schema{Properties: props, Required: slices.Concat(doc.Required, branch.Required)}
	}
	return out, nil
}

func scanRetired(provider Provider, tool, label, prefix string, node *schema) error {
	if node == nil {
		return nil
	}
	var problems []error
	check := func(path string) {
		if RetiredInput(tool, path) {
			problems = append(problems, fmt.Errorf("%s %s %s: retired input", provider, label, path))
		}
	}
	for _, name := range node.Required {
		check(prefix + name)
	}
	for _, name := range slices.Sorted(maps.Keys(node.Properties)) {
		prop := node.Properties[name]
		check(prefix + name)
		if prop != nil {
			for _, alias := range prop.Aliases {
				check(prefix + alias)
			}
		}
		problems = append(problems, scanRetired(provider, tool, label, prefix+name+".", prop))
	}
	for _, branch := range slices.Concat(node.OneOf, node.AnyOf, node.AllOf) {
		branchLabel := label
		if branch != nil && branch.Properties["action"] != nil && branch.Properties["action"].Const != "" {
			branchLabel = tool + "." + branch.Properties["action"].Const
		}
		problems = append(problems, scanRetired(provider, tool, branchLabel, prefix, branch))
	}
	if len(node.Items) != 0 {
		var items []*schema
		if node.Items[0] == '[' {
			if err := json.Unmarshal(node.Items, &items); err != nil {
				return err
			}
		} else {
			var item *schema
			if err := json.Unmarshal(node.Items, &item); err != nil {
				return err
			}
			items = append(items, item)
		}
		for _, item := range items {
			problems = append(problems, scanRetired(provider, tool, label, prefix, item))
		}
	}
	return errors.Join(problems...)
}

func checkArgumentPaths(provider Provider, tool string, doc *schema, actions map[string]*schema) error {
	var problems []error
	for _, action := range slices.Sorted(maps.Keys(actions)) {
		paths := doc.Paths[action]
		label := fmt.Sprintf("%s %s.%s", provider, tool, action)
		if !slices.Contains(paths, "action") {
			problems = append(problems, fmt.Errorf("%s: missing argument path policy", label))
		}
		for _, path := range paths {
			if RetiredInput(tool, path) {
				problems = append(problems, fmt.Errorf("%s %s: retired argument path", label, path))
			}
		}
		for _, path := range propertyPaths(actions[action], "") {
			if !slices.Contains(paths, path) {
				problems = append(problems, fmt.Errorf("%s %s: advertised input missing from argument paths", label, path))
			}
		}
	}
	for _, action := range slices.Sorted(maps.Keys(doc.Paths)) {
		if actions[action] == nil {
			problems = append(problems, fmt.Errorf("%s %s.%s: argument paths for undeclared action", provider, tool, action))
		}
	}
	return errors.Join(problems...)
}

func propertyPaths(node *schema, prefix string) []string {
	var out []string
	for _, key := range slices.Sorted(maps.Keys(node.Properties)) {
		child := node.Properties[key]
		path := prefix + key
		if child == nil || len(child.Properties) == 0 {
			out = append(out, path)
			continue
		}
		out = append(out, propertyPaths(child, path+".")...)
	}
	return out
}

// UpdateFieldsFromSchema reads the two closed update_fields objects directly.
func UpdateFieldsFromSchema(raw []byte) (map[string][]string, error) {
	var doc schema
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	actions, err := actionSchemas("tasks", &doc)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, action := range []string{"update", "batch"} {
		if actions[action] == nil || actions[action].Properties["update_fields"] == nil {
			return nil, fmt.Errorf("tasks.%s: missing update_fields", action)
		}
		out[action] = slices.Sorted(maps.Keys(actions[action].Properties["update_fields"].Properties))
	}
	return out, nil
}
