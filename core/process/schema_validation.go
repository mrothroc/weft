package process

import (
	"fmt"
	"sort"
	"strings"
)

// SchemaValidationOptions configures lifecycle/schema drift checks.
type SchemaValidationOptions struct {
	// DeprecatedSchemaStates allows schema-only statuses that are retained for
	// legacy stored rows but intentionally omitted from the active YAML graph.
	DeprecatedSchemaStates []string
}

// VerifyStates ensures each state either exists in the canonical status set for
// the backing entity or declares a valid route projection. The comparison is one-way:
// unprojected states must be a subset of schema states, but schemas may include
// additional statuses that the workflow never transitions through.
func VerifyStates(def *ProcessDefinition, schemaStates []string, entityName string) error {
	if def == nil {
		return fmt.Errorf("verify process states for %q: process definition is nil", entityName)
	}
	if len(schemaStates) == 0 {
		return fmt.Errorf("verify process %q against %q: schema state set is empty", def.Name, entityName)
	}

	allowed, allowedList := normalizeStates(schemaStates)
	if err := ValidateStatusProjections(def, schemaStates); err != nil {
		return fmt.Errorf("verify process %q against %q: %w", def.Name, entityName, err)
	}

	var unknown []string
	for state, definition := range def.States {
		if definition.StatusProjection != "" {
			continue
		}
		if _, ok := allowed[state]; !ok {
			unknown = append(unknown, state)
		}
	}
	if len(unknown) == 0 {
		return nil
	}

	sort.Strings(unknown)
	return fmt.Errorf(
		"process %q declares unknown %s state(s): %s (allowed: %s)",
		def.Name,
		entityName,
		strings.Join(unknown, ", "),
		strings.Join(allowedList, ", "),
	)
}

// ValidateAgainstSchema verifies that the unprojected process states and schema
// define the same active status set. Deprecated schema-only states may be allowlisted so legacy
// stored values do not block startup.
func ValidateAgainstSchema(def *ProcessDefinition, schemaStates []string, entityName string, opts SchemaValidationOptions) error {
	if err := VerifyStates(def, schemaStates, entityName); err != nil {
		return err
	}

	var publicStates []string
	for name, state := range def.States {
		if state.StatusProjection == "" {
			publicStates = append(publicStates, name)
		}
	}
	processStates, processList := normalizeStates(publicStates)
	_, schemaList := normalizeStates(schemaStates)
	deprecatedStateSet, deprecatedList := normalizeStates(opts.DeprecatedSchemaStates)

	var missingFromProcess []string
	for _, state := range schemaList {
		if _, ok := processStates[state]; ok {
			continue
		}
		if _, ok := deprecatedStateSet[state]; ok {
			continue
		}
		missingFromProcess = append(missingFromProcess, state)
	}
	if len(missingFromProcess) == 0 {
		return nil
	}

	message := fmt.Sprintf(
		"schema declares %s state(s) missing from process %q: %s (process states: %s)",
		entityName,
		def.Name,
		strings.Join(missingFromProcess, ", "),
		strings.Join(processList, ", "),
	)
	if len(deprecatedList) > 0 {
		message += fmt.Sprintf(" (deprecated allowed: %s)", strings.Join(deprecatedList, ", "))
	}
	return fmt.Errorf("%s", message)
}

func normalizeStates(states []string) (map[string]struct{}, []string) {
	normalized := make(map[string]struct{}, len(states))
	list := make([]string, 0, len(states))
	for _, state := range states {
		state = strings.TrimSpace(state)
		if state == "" {
			continue
		}
		if _, seen := normalized[state]; seen {
			continue
		}
		normalized[state] = struct{}{}
		list = append(list, state)
	}
	sort.Strings(list)
	return normalized, list
}

func sortedProcessStates(def *ProcessDefinition) []string {
	if def == nil {
		return nil
	}

	states := make([]string, 0, len(def.States))
	for state := range def.States {
		states = append(states, state)
	}
	sort.Strings(states)
	return states
}
