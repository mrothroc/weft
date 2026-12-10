package mcp

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

const actionDiscoveryKey = "x-weft-internal-action-discovery"
const actionDescriptionHeader = "Required inputs by action (schema; use exposed action enum):\n"
const maxActionDescriptionBytes = 2048

// SchemaRenderError identifies a declaration that cannot be summarized faithfully.
type SchemaRenderError struct {
	Action string
	Path   string
	Reason string
}

func (e *SchemaRenderError) Error() string {
	return fmt.Sprintf("action %q at %s: %s", e.Action, e.Path, e.Reason)
}

// actionDiscovery is immutable host-only information retained across flattening.
// JSON-supplied values cannot impersonate this private Go type.
type actionDiscovery struct {
	suffix       string
	actions      []string
	requirements map[string]ActionRequirements
	err          error
}

// PluginToolDescription preserves plugin guidance and adds schema-derived inputs.
// An action declaration never succeeds with partial or empty signatures.
func PluginToolDescription(description string, schema map[string]any) (string, error) {
	discovery := discoverActionInputs(schema)
	if discovery.err != nil {
		return "", discovery.err
	}
	if discovery.suffix == "" {
		return description, nil
	}
	rendered := discovery.suffix
	if description != "" {
		rendered = description + "\n\n" + rendered
	}
	if len(rendered) > maxActionDescriptionBytes {
		return "", &SchemaRenderError{Path: "/description", Reason: fmt.Sprintf("description is %d UTF-8 bytes; maximum is %d", len(rendered), maxActionDescriptionBytes)}
	}
	return rendered, nil
}

func discoverActionInputs(schema map[string]any) *actionDiscovery {
	if raw, exists := schema[actionDiscoveryKey]; exists {
		if discovery, ok := raw.(*actionDiscovery); ok && discovery != nil {
			return discovery
		}
		return &actionDiscovery{err: &SchemaRenderError{Path: "/" + actionDiscoveryKey, Reason: "invalid host-private discovery carrier"}}
	}
	views, err := pluginActionViews(schema)
	if err != nil {
		return &actionDiscovery{err: err}
	}
	if len(views) == 0 {
		return &actionDiscovery{}
	}
	discovery := &actionDiscovery{requirements: make(map[string]ActionRequirements, len(views))}
	var signatures []string
	budget := &actionTraversalBudget{}
	for _, view := range views {
		inputs := &actionInputs{name: view.name, fields: map[string][]fieldConstraint{}, required: map[string]bool{}, budget: budget}
		if err := inputs.collect(view.root, "", 0); err != nil {
			return &actionDiscovery{err: err}
		}
		if view.branch != nil {
			if err := inputs.collect(view.branch, view.path, 0); err != nil {
				return &actionDiscovery{err: err}
			}
		}
		requirements := inputs.requirements()
		text, err := inputs.render(requirements)
		if err != nil {
			return &actionDiscovery{err: err}
		}
		signatures = append(signatures, signatureName(view.name)+"("+text+")")
		discovery.actions = append(discovery.actions, view.name)
		discovery.requirements[view.name] = requirements
	}
	sort.Strings(signatures)
	sort.Strings(discovery.actions)
	discovery.suffix = actionDescriptionHeader + strings.Join(signatures, "; ")
	return discovery
}

func signatureName(name string) string {
	for i, r := range name {
		validRune := unicode.IsLetter(r) || r == '_' || r == '-' || i > 0 && unicode.IsDigit(r)
		if !validRune {
			return fmt.Sprintf("%q", name)
		}
	}
	if name == "" {
		return `""`
	}
	return name
}

func schemaPointer(path, key string) string {
	return path + "/" + strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}
