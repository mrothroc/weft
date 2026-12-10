package executor

import "wefthq.dev/weft/internal/process"

// ComputeProcessState builds a ProcessState from a process definition and the
// current status. Transition and gate semantics come from the active process,
// not from executor-owned domain tables.
func ComputeProcessState(status string, def *process.ProcessDefinition) ProcessState {
	return ProcessState{
		CurrentState:         status,
		AvailableTransitions: availableTransitions(status, def),
		GateRequirements:     gateRequirements(status, def),
	}
}

func availableTransitions(status string, def *process.ProcessDefinition) []string {
	if def == nil {
		return nil
	}

	seen := make(map[string]struct{})
	var out []string
	appendUnique := func(target string) {
		if target == "" || target == status {
			return
		}
		if _, ok := seen[target]; ok {
			return
		}
		seen[target] = struct{}{}
		out = append(out, target)
	}

	for _, target := range def.Transitions[status] {
		appendUnique(target)
	}
	for _, target := range def.Universal {
		appendUnique(target)
	}
	return out
}

func gateRequirements(status string, def *process.ProcessDefinition) []GateRequirement {
	if def == nil {
		return nil
	}

	out := make([]GateRequirement, 0)
	for _, binding := range def.GateBindings {
		if binding.From != status {
			continue
		}
		out = append(out, GateRequirement{
			TransitionFrom: binding.From,
			TransitionTo:   binding.To,
			GateType:       binding.Gate,
		})
	}
	return out
}
