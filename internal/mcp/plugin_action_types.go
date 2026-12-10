package mcp

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
)

type fieldTypes map[string]bool

func renderFieldConstraints(constraints []fieldConstraint) (string, error) {
	var types fieldTypes
	var values map[string]any
	for _, constraint := range constraints {
		current, literals, err := parseFieldConstraint(constraint)
		if err != nil {
			return "", err
		}
		if current != nil {
			types = intersectFieldTypes(types, current)
			if len(types) == 0 {
				return "", fieldTypeError(constraint.path, "conflicting required-field types")
			}
		}
		if literals != nil {
			values = intersectFieldValues(values, literals)
			if len(values) == 0 {
				return "", fieldTypeError(constraint.path, "conflicting required-field enums")
			}
		}
	}
	path := constraints[len(constraints)-1].path
	if types == nil && values != nil {
		types = fieldTypes{}
		for _, value := range values {
			types[literalType(value)] = true
		}
	}
	if len(types) == 0 {
		return "", fieldTypeError(path, "required field has no supported type")
	}
	if values != nil {
		for key, value := range values {
			kind := literalType(value)
			acceptsKind := types[kind] || kind == "integer" && types["number"]
			if !acceptsKind {
				delete(values, key)
			}
		}
		if len(values) == 0 {
			return "", fieldTypeError(path, "enum conflicts with required-field type")
		}
	}
	kinds := make([]string, 0, len(types))
	for kind := range types {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	rendered := strings.Join(kinds, "|")
	if values != nil {
		literals := make([]string, 0, len(values))
		for key := range values {
			literals = append(literals, key)
		}
		sort.Strings(literals)
		rendered += "{" + strings.Join(literals, "|") + "}"
	}
	return rendered, nil
}

func fieldTypeError(path, reason string) error { return &SchemaRenderError{Path: path, Reason: reason} }

func parseFieldConstraint(constraint fieldConstraint) (fieldTypes, map[string]any, error) {
	prop := constraint.schema
	for _, key := range []string{"$ref", "$dynamicRef", "$recursiveRef", "if", "then", "else", "not", "allOf", "anyOf", "oneOf"} {
		if _, exists := prop[key]; exists {
			return nil, nil, fieldTypeError(constraint.path+"/"+key, "unsupported required-field constraint")
		}
	}
	types, err := declaredFieldTypes(prop, constraint.path)
	if err != nil {
		return nil, nil, err
	}
	values, err := declaredFieldValues(prop, constraint.path)
	return types, values, err
}

func declaredFieldTypes(prop map[string]any, path string) (fieldTypes, error) {
	raw, exists := prop["type"]
	if !exists {
		return nil, nil
	}
	var names []string
	if name, ok := raw.(string); ok {
		names = []string{name}
	} else {
		var err error
		names, err = schemaNames(raw)
		if err != nil {
			return nil, fieldTypeError(path+"/type", "expected JSON type or type array")
		}
	}
	types := fieldTypes{}
	for _, name := range names {
		switch name {
		case "string", "number", "integer", "boolean", "object", "array", "null":
			types[name] = true
		default:
			return nil, fieldTypeError(path+"/type", "unknown JSON type")
		}
	}
	if len(types) == 0 {
		return nil, fieldTypeError(path+"/type", "empty type array")
	}
	if types["number"] {
		delete(types, "integer")
	}
	return types, nil
}

func declaredFieldValues(prop map[string]any, path string) (map[string]any, error) {
	var values map[string]any
	if raw, exists := prop["enum"]; exists {
		var literals []any
		switch enum := raw.(type) {
		case []any:
			literals = enum
		case []string:
			for _, s := range enum {
				literals = append(literals, s)
			}
		default:
			return nil, fieldTypeError(path+"/enum", "expected enum array")
		}
		if len(literals) == 0 {
			return nil, fieldTypeError(path+"/enum", "empty enum array")
		}
		var err error
		values, err = canonicalFieldValues(literals, path+"/enum")
		if err != nil {
			return nil, err
		}
	}
	if value, exists := prop["const"]; exists {
		literal, err := canonicalFieldValues([]any{value}, path+"/const")
		if err != nil {
			return nil, err
		}
		values = intersectFieldValues(values, literal)
		if len(values) == 0 {
			return nil, fieldTypeError(path+"/const", "const conflicts with enum")
		}
	}
	return values, nil
}

func canonicalFieldValues(literals []any, path string) (map[string]any, error) {
	values := map[string]any{}
	for _, literal := range literals {
		data, err := json.Marshal(literal)
		if err != nil {
			return nil, fieldTypeError(path, fmt.Sprintf("invalid enum literal: %v", err))
		}
		var normalized any
		if err := json.Unmarshal(data, &normalized); err != nil {
			return nil, fieldTypeError(path, "invalid JSON literal")
		}
		values[string(data)] = normalized
	}
	return values, nil
}

func intersectFieldTypes(left, right fieldTypes) fieldTypes {
	if left == nil {
		return right
	}
	intersection := fieldTypes{}
	for a := range left {
		for b := range right {
			if a == b {
				intersection[a] = true
			} else if a == "number" && b == "integer" || a == "integer" && b == "number" {
				intersection["integer"] = true
			}
		}
	}
	return intersection
}

func intersectFieldValues(left, right map[string]any) map[string]any {
	if left == nil {
		return right
	}
	intersection := map[string]any{}
	for key, value := range left {
		if _, ok := right[key]; ok {
			intersection[key] = value
		}
	}
	return intersection
}

func literalType(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64:
		if math.Trunc(v) == v {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	default:
		return "object"
	}
}
