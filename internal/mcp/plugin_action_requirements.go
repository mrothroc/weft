package mcp

import (
	"fmt"
	"slices"
	"strings"
)

// ActionRequirements is an immutable presence contract from plugin discovery.
type ActionRequirements struct {
	names        []string
	alternatives []*requiredExpression
}

// PluginActionNames returns the action names recognized by discovery.
func PluginActionNames(schema map[string]any) []string {
	return slices.Clone(discoverActionInputs(schema).actions)
}

// PluginActionRequirements returns the contract compiled when flattening schema.
func PluginActionRequirements(schema map[string]any, action string) (ActionRequirements, bool) {
	discovery, _ := schema[actionDiscoveryKey].(*actionDiscovery)
	if discovery == nil {
		return ActionRequirements{}, false
	}
	requirements, ok := discovery.requirements[action]
	return requirements, ok
}

// RequiredNames returns the unconditional fields in deterministic order.
func (r ActionRequirements) RequiredNames() []string {
	return slices.Clone(r.names)
}

// AlternativeDescriptions describes the groups using the caller's field labels.
func (r ActionRequirements) AlternativeDescriptions(label func(string) string) []string {
	var descriptions []string
	for _, expression := range r.alternatives {
		descriptions = append(descriptions, expression.describe(label))
	}
	return descriptions
}

// Validate checks presence. source returns an empty string for an omitted field
// and otherwise describes its origin for a conflict diagnostic.
func (r ActionRequirements) Validate(label, source func(string) string) error {
	for _, name := range r.names {
		if source(name) == "" {
			return fmt.Errorf("missing required input %s", label(name))
		}
	}
	for _, expression := range r.alternatives {
		result := expression.match(source)
		if result.matched {
			continue
		}
		if len(result.conflict) != 0 {
			return fmt.Errorf("conflicting inputs: exactly one alternative is allowed, but these match: %s", strings.Join(result.conflict, " and "))
		}
		return fmt.Errorf("required inputs: %s", expression.describe(label))
	}
	return nil
}

func (e *requiredExpression) describe(label func(string) string) string {
	var parts []string
	for _, name := range e.names {
		if name != "action" {
			parts = append(parts, label(name))
		}
	}
	for _, child := range e.children {
		parts = append(parts, child.describe(label))
	}
	switch e.kind {
	case "any":
		return "at least one of (" + strings.Join(parts, " or ") + ")"
	case "one":
		return "exactly one of (" + strings.Join(parts, " or ") + ")"
	default:
		if len(parts) == 0 {
			return "no additional inputs"
		}
		return strings.Join(parts, " and ")
	}
}

type requirementMatch struct {
	matched  bool
	sources  []string
	conflict []string
}

func (e *requiredExpression) match(source func(string) string) requirementMatch {
	if e.kind != "" {
		return e.matchAlternatives(source)
	}
	result := requirementMatch{matched: true}
	for _, name := range e.names {
		value := source(name)
		if value == "" {
			return requirementMatch{}
		}
		if name != "action" {
			result.sources = append(result.sources, value)
		}
	}
	for _, child := range e.children {
		match := child.match(source)
		if !match.matched {
			return match
		}
		result.sources = append(result.sources, match.sources...)
	}
	return result
}

func (e *requiredExpression) matchAlternatives(source func(string) string) requirementMatch {
	var matches []requirementMatch
	var nestedConflict []string
	for _, child := range e.children {
		match := child.match(source)
		if match.matched {
			if e.kind == "any" {
				return match
			}
			matches = append(matches, match)
		} else if nestedConflict == nil {
			nestedConflict = match.conflict
		}
	}
	switch len(matches) {
	case 0:
		return requirementMatch{conflict: nestedConflict}
	case 1:
		return matches[0]
	default:
		var conflict []string
		for _, match := range matches {
			label := strings.Join(match.sources, ", ")
			if label == "" {
				label = "no additional inputs"
			}
			conflict = append(conflict, "("+label+")")
		}
		return requirementMatch{conflict: conflict}
	}
}
