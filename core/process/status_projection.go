package process

import "fmt"

// ValidateStatusProjections checks opaque route projections against the caller's
// canonical status vocabulary. A route cannot itself be a status, and its target
// must be a public status, never another route. Schema validation and lifecycle
// generators use this same rule; core supplies no status names of its own.
func ValidateStatusProjections(def *ProcessDefinition, schemaStates []string) error {
	if def == nil {
		return fmt.Errorf("validate status projections: process definition is nil")
	}
	allowed, _ := normalizeStates(schemaStates)
	for _, name := range sortedProcessStates(def) {
		target := def.States[name].StatusProjection
		if target == "" {
			continue
		}
		if _, public := allowed[name]; public || target == name {
			return fmt.Errorf("state %q cannot be both a route and a public status", name)
		}
		if def.States[target].StatusProjection != "" {
			return fmt.Errorf("status_projection on %q targets route %q, not a public status", name, target)
		}
		if _, ok := allowed[target]; !ok {
			return fmt.Errorf("status_projection on %q names unknown status %q", name, target)
		}
	}
	return nil
}
