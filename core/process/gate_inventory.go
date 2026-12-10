package process

import (
	"fmt"
	"strings"
)

// GateInventory is a static provider declaration. Source identifies the plugin,
// version and manifest origin; names are opaque to core. This is not evidence
// of callable handlers or correct runtime routing.
type GateInventory struct {
	Source string
	Names  []string
}

// ValidateGateInventory checks binding membership in the supplied declarations.
// It returns explicit warnings when an author opt-out tolerates an absent name.
// Present names pass silently. Callers must display warnings alongside the result.
// Structural validation remains the responsibility of ParseAndValidate.
func ValidateGateInventory(def *ProcessDefinition, inventories []GateInventory) ([]string, error) {
	if def == nil {
		return nil, fmt.Errorf("process definition is required for gate inventory validation")
	}
	names := make(map[string]bool)
	declarations := []string{}
	for _, inventory := range inventories {
		available := []string{}
		for _, name := range inventory.Names {
			if name != "" {
				names[name] = true
				available = append(available, name)
			}
		}
		source := inventory.Source
		if source == "" {
			source = "source unspecified"
		}
		availableDescription := strings.Join(UniqueSortedNames(available), ", ")
		if availableDescription == "" {
			availableDescription = "(none)"
		}
		declarations = append(declarations, source+"; available gates: "+availableDescription)
	}
	description := "empty; no active plugin supplies gate declarations"
	if len(declarations) > 0 {
		description = "active static gate declarations: " + strings.Join(UniqueSortedNames(declarations), "; ")
	}
	var warnings, failures []string
	for _, binding := range def.GateBindings {
		if names[binding.Gate] {
			continue
		}
		if binding.AllowUnresolved != "" {
			warnings = append(warnings, fmt.Sprintf("WARNING: gate resolution was not verified for gate %q on %q -> %q; allow_unresolved reason: %q; inventory: %s", binding.Gate, binding.From, binding.To, binding.AllowUnresolved, description))
			continue
		}
		failures = append(failures, fmt.Sprintf("gate %q on %q -> %q is absent from inventory: %s", binding.Gate, binding.From, binding.To, description))
	}
	if len(failures) > 0 {
		return warnings, fmt.Errorf("%s. Static membership does not verify handler availability or worker routing. Install the declaring plugin, correct the gate name, or explicitly set allow_unresolved to a nonblank reason on that binding", strings.Join(failures, "; "))
	}
	return warnings, nil
}
