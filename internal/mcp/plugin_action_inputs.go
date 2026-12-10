package mcp

import (
	"fmt"
	"sort"
	"strings"
)

type fieldConstraint struct {
	schema map[string]any
	path   string
}
type requiredExpression struct {
	kind     string
	names    []string
	children []*requiredExpression
}
type actionTraversalBudget struct{ branches int }
type actionInputs struct {
	name        string
	fields      map[string][]fieldConstraint
	required    map[string]bool
	expressions []*requiredExpression
	budget      *actionTraversalBudget
}

func (a *actionInputs) fail(path, reason string) error {
	return &SchemaRenderError{Action: a.name, Path: path, Reason: reason}
}

func (a *actionInputs) collect(schema map[string]any, path string, depth int) error {
	if depth > 32 {
		return a.fail(path, "schema traversal exceeds 32 levels")
	}
	if err := a.checkObjectKeys(schema, path, false); err != nil {
		return err
	}
	if raw, exists := schema["properties"]; exists {
		props, ok := raw.(map[string]any)
		if !ok {
			return a.fail(path+"/properties", "expected property object")
		}
		for name, raw := range props {
			prop, ok := raw.(map[string]any)
			if !ok {
				return a.fail(schemaPointer(path+"/properties", name), "expected property schema object")
			}
			if name != "action" {
				a.fields[name] = append(a.fields[name], fieldConstraint{prop, schemaPointer(path+"/properties", name)})
			}
		}
	}
	names, err := a.requiredNames(schema, path)
	if err != nil {
		return err
	}
	for _, name := range names {
		if name != "action" {
			a.required[name] = true
		}
	}
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		if _, exists := schema[key]; !exists {
			continue
		}
		branches, err := a.branches(schema[key], path+"/"+key)
		if err != nil {
			return err
		}
		if key == "allOf" {
			for i, b := range branches {
				if err := a.collect(b, fmt.Sprintf("%s/allOf/%d", path, i), depth+1); err != nil {
					return err
				}
			}
		} else {
			expression, err := a.alternatives(key, branches, path+"/"+key, depth+1)
			if err != nil {
				return err
			}
			a.expressions = append(a.expressions, expression)
		}
	}
	return nil
}

func (a *actionInputs) requiredNames(schema map[string]any, path string) ([]string, error) {
	raw, exists := schema["required"]
	if !exists {
		return nil, nil
	}
	names, err := schemaNames(raw)
	if err != nil {
		return nil, a.fail(path+"/required", "expected required string array")
	}
	seen := map[string]bool{}
	for _, name := range names {
		if name == "" || seen[name] {
			return nil, a.fail(path+"/required", "empty or duplicate required field")
		}
		seen[name] = true
	}
	return names, nil
}

func (a *actionInputs) branches(raw any, path string) ([]map[string]any, error) {
	values, ok := raw.([]any)
	if !ok || len(values) == 0 {
		return nil, a.fail(path, "expected nonempty branch array")
	}
	a.budget.branches += len(values)
	if a.budget.branches > 128 {
		return nil, a.fail(path, "requirement traversal exceeds 128 branches")
	}
	branches := make([]map[string]any, 0, len(values))
	for i, value := range values {
		branch, ok := value.(map[string]any)
		if !ok {
			return nil, a.fail(fmt.Sprintf("%s/%d", path, i), "expected branch object")
		}
		branches = append(branches, branch)
	}
	return branches, nil
}

func (a *actionInputs) alternatives(key string, branches []map[string]any, path string, depth int) (*requiredExpression, error) {
	expression := &requiredExpression{kind: map[string]string{"anyOf": "any", "oneOf": "one", "allOf": ""}[key]}
	for i, branch := range branches {
		child, err := a.presenceExpression(branch, fmt.Sprintf("%s/%d", path, i), depth)
		if err != nil {
			return nil, err
		}
		expression.children = append(expression.children, child)
	}
	return expression, nil
}

func (a *actionInputs) presenceExpression(schema map[string]any, path string, depth int) (*requiredExpression, error) {
	if depth > 32 {
		return nil, a.fail(path, "schema traversal exceeds 32 levels")
	}
	if err := a.checkObjectKeys(schema, path, true); err != nil {
		return nil, err
	}
	names, err := a.requiredNames(schema, path)
	if err != nil {
		return nil, err
	}
	expression := &requiredExpression{names: names}
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		if raw, exists := schema[key]; exists {
			branches, err := a.branches(raw, path+"/"+key)
			if err != nil {
				return nil, err
			}
			child, err := a.alternatives(key, branches, path+"/"+key, depth+1)
			if err != nil {
				return nil, err
			}
			expression.children = append(expression.children, child)
		}
	}
	return expression, nil
}

func (a *actionInputs) checkObjectKeys(schema map[string]any, path string, presenceOnly bool) error {
	allowed := map[string]bool{
		"type": true, "properties": !presenceOnly, "required": true, "allOf": true, "anyOf": true, "oneOf": true,
		"$schema": true, "$id": true, "$comment": true, "title": true, "description": true, "default": true,
		"examples": true, "deprecated": true, "readOnly": true, "writeOnly": true, "additionalProperties": !presenceOnly,
		"definitions": true, "$defs": true,
	}
	keys := make([]string, 0, len(schema))
	for key := range schema {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !allowed[key] && !strings.HasPrefix(key, "x-") {
			return a.fail(schemaPointer(path, key), "unsupported object constraint")
		}
	}
	if kind, exists := schema["type"]; exists && kind != "object" {
		return a.fail(path+"/type", "action input must be an object")
	}
	return nil
}

func (a *actionInputs) requirements() ActionRequirements {
	names := make([]string, 0, len(a.required))
	for name := range a.required {
		names = append(names, name)
	}
	sort.Strings(names)
	return ActionRequirements{names: names, alternatives: a.expressions}
}

func (a *actionInputs) render(requirements ActionRequirements) (string, error) {
	var parts []string
	for _, name := range requirements.names {
		text, err := a.field(name)
		if err != nil {
			return "", err
		}
		parts = append(parts, text)
	}
	var expressions []string
	for _, expression := range requirements.alternatives {
		text, err := a.renderExpression(expression)
		if err != nil {
			return "", err
		}
		expressions = append(expressions, text)
	}
	sort.Strings(expressions)
	return strings.Join(append(parts, expressions...), ","), nil
}

func (a *actionInputs) renderExpression(expression *requiredExpression) (string, error) {
	parts := map[string]bool{}
	for _, name := range expression.names {
		if name == "action" {
			continue
		}
		text, err := a.field(name)
		if err != nil {
			return "", err
		}
		parts[text] = true
	}
	// Alternatives must retain duplicate operands: removing them changes oneOf.
	var children []string
	for _, child := range expression.children {
		text, err := a.renderExpression(child)
		if err != nil {
			return "", err
		}
		children = append(children, text)
	}
	if expression.kind != "" {
		sort.Strings(children)
		return expression.kind + "(" + strings.Join(children, "|") + ")", nil
	}
	for _, child := range children {
		parts[child] = true
	}
	ordered := make([]string, 0, len(parts))
	for part := range parts {
		ordered = append(ordered, part)
	}
	sort.Strings(ordered)
	if len(ordered) == 1 {
		return ordered[0], nil
	}
	return "(" + strings.Join(ordered, ",") + ")", nil
}

func (a *actionInputs) field(name string) (string, error) {
	constraints := a.fields[name]
	if len(constraints) == 0 {
		return "", a.fail(schemaPointer("/properties", name), "required field has no declared property")
	}
	kind, err := renderFieldConstraints(constraints)
	if err != nil {
		if typed, ok := err.(*SchemaRenderError); ok {
			typed.Action = a.name
		}
		return "", err
	}
	return signatureName(name) + ":" + kind, nil
}
