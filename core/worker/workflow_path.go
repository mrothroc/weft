package worker

import (
	"slices"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

func selectWorkflowSuccessor(def *process.ProcessDefinition, sm *process.StateMachine, plan *WorkflowRangePlan, from, target string) (string, bool) {
	if plan == nil {
		return process.FirstValidTarget(def, sm, from, target)
	}
	i := slices.Index(plan.States, from)
	if i < 0 || i+1 >= len(plan.States) {
		return "", false
	}
	to := plan.States[i+1]
	return to, sm.IsLegalTransition(from, to)
}

func selectWorkflowWorkGate(def *process.ProcessDefinition, sm *process.StateMachine, plan *WorkflowRangePlan, current string, mode executor.ExecutionMode) ([]string, string, string, bool) {
	names, from, to, found := selectWorkflowGateAhead(def, sm, plan, current)
	if mode != executor.ExecutionLegacy && from != current && def.WorkStates()[from] {
		found = false
	}
	return names, from, to, found
}

func selectWorkflowGateAhead(def *process.ProcessDefinition, sm *process.StateMachine, plan *WorkflowRangePlan, from string) ([]string, string, string, bool) {
	if plan == nil {
		return findGateAhead(def, sm, from)
	}
	mid, ok := selectWorkflowSuccessor(def, sm, plan, from, plan.Range.End)
	if !ok {
		return nil, "", "", false
	}
	names := func(a, b string) []string { return namesForBindings(def, bindingOccurrences(def, a, b, false)) }
	if n := names(from, mid); len(n) > 0 {
		return n, from, mid, true
	}
	if mid == plan.Range.End || def.WorkStates()[mid] {
		return nil, "", "", false
	}
	to, ok := selectWorkflowSuccessor(def, sm, plan, mid, plan.Range.End)
	if !ok {
		return nil, "", "", false
	}
	if n := names(mid, to); len(n) > 0 {
		return n, mid, to, true
	}
	return nil, "", "", false
}

// findGateAhead checks all legal direct edges before checking legal two-hop
// edges. Both passes follow the definition's transition order.
func findGateAhead(def *process.ProcessDefinition, sm *process.StateMachine, from string) (gateNames []string, gateFrom, gateTo string, found bool) {
	targets := def.Transitions[from]
	for _, to := range targets {
		if !sm.IsLegalTransition(from, to) {
			continue
		}
		if names := namesForBindings(def, bindingOccurrences(def, from, to, false)); len(names) > 0 {
			return names, from, to, true
		}
	}
	for _, mid := range targets {
		if !sm.IsLegalTransition(from, mid) {
			continue
		}
		for _, to := range def.Transitions[mid] {
			if !sm.IsLegalTransition(mid, to) {
				continue
			}
			if names := namesForBindings(def, bindingOccurrences(def, mid, to, false)); len(names) > 0 {
				return names, mid, to, true
			}
		}
	}
	return nil, "", "", false
}
