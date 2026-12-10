package worker

import (
	"cmp"
	"fmt"
	"slices"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

// ExecutableStage identifies a work state and its canonical execution settings.
// Execution belongs to the frozen process definition and is read-only.
type ExecutableStage struct {
	Name      string
	Execution *process.ExecutionSettings
}

// ResolveWorkflowExecutionBounds resolves the entry and arrival target for a
// validated workflow spec and checks placement admission. A non-nil plan
// represents an explicit range compiled against def using CompileWorkflowRange.
func ResolveWorkflowExecutionBounds(spec executor.WorkflowSpec, def *process.ProcessDefinition, profile executor.PlacementExecutionProfile, contract executor.TaskContract, plan *WorkflowRangePlan) (entry, target string, err error) {
	entry, target, _, err = resolveWorkflowExecution(spec, def, profile, contract, plan)
	return entry, target, err
}

func resolveWorkflowExecution(spec executor.WorkflowSpec, def *process.ProcessDefinition, profile executor.PlacementExecutionProfile, contract executor.TaskContract, plan *WorkflowRangePlan) (entry, target string, mode executor.ExecutionMode, err error) {
	if def == nil {
		return "", "", "", fmt.Errorf("process definition is required to resolve workflow execution bounds")
	}
	target = spec.TargetState
	if plan != nil {
		target = plan.Range.End
	}
	entry, target, err = resolveWorkflowCursor(def, "", spec.StartState, target)
	if err != nil {
		return "", "", "", err
	}
	mode, err = executor.ExecutionModeWithProfile(profile, def, contract, executor.ExecutionPlacementBounds{
		StartState: entry, TargetState: target, StageRange: plan != nil, RangeHandoff: plan != nil && plan.Import != nil,
	})
	if err != nil {
		return "", "", "", err
	}
	if plan != nil && spec.StartState != plan.Range.Entry {
		return "", "", "", &RangeError{Reason: "RANGE_START_MISMATCH", Entry: plan.Range.Entry, End: plan.Range.End, Current: spec.StartState}
	}
	return entry, target, mode, nil
}

// ExecutableStages returns the work states that may invoke an engine in one
// acquisition, ordered by state name. Gate and engine results are unknown at
// admission, so the roster includes continuations from passes and in-run
// revisions. It requires the same frozen inputs as ResolveWorkflowExecutionBounds
// and refuses a reachable artifact hook whose route would be decided at runtime.
func ExecutableStages(spec executor.WorkflowSpec, def *process.ProcessDefinition, profile executor.PlacementExecutionProfile, contract executor.TaskContract, plan *WorkflowRangePlan) ([]ExecutableStage, error) {
	entry, target, mode, err := resolveWorkflowExecution(spec, def, profile, contract, plan)
	if err != nil {
		return nil, err
	}
	sm := process.NewStateMachine(def)
	work := def.WorkStates()
	seen := make(map[string]bool, len(def.States))
	var stages []ExecutableStage

	// Walk free continuations before advancing to the next layer of rewinds.
	// The first visit to a state therefore has the most remaining credit.
	// Each rewind layer needs one more rerun credit. The budget rule stays with
	// the RevisionBudget owner; admission only asks it per layer.
	layer := 0
	frontier := []string{entry}
	for len(frontier) > 0 {
		var rewinds []string
		for _, seed := range frontier {
			current := seed
			for current != "" && !seen[current] {
				seen[current] = true
				state := def.States[current]
				if current == target || state.Terminal || (current != entry && stateEscalationHandler(def, current) != "") {
					break
				}
				if work[current] {
					state.Name = current
					if executor.CheckStageExecutionWithProfile(mode, profile, state) != nil {
						break
					}
					if state.ArtifactHook != nil {
						return nil, fmt.Errorf("workflow state %q has an opaque artifact route", current)
					}
					stages = append(stages, ExecutableStage{Name: current, Execution: state.Execution})
					if _, _, to, found := selectWorkflowWorkGate(def, sm, plan, current, mode); found {
						// Work-gate rejection can invoke this same state with less
						// credit. The current visit already covers its continuations.
						current = to
						continue
					}
				}

				next, ok := selectWorkflowSuccessor(def, sm, plan, current, target)
				if !ok {
					break
				}
				if executor.RerunAdmissible(contract, layer) && !work[current] && len(bindingOccurrences(def, current, next, true)) > 0 {
					rewinds = appendWorkflowRewinds(rewinds, def, work, plan, current)
				}
				current = next
			}
		}
		// Stable ordering also makes a refusal on a rewound branch reproducible.
		slices.Sort(rewinds)
		frontier = slices.Compact(rewinds)
		layer++
	}
	slices.SortFunc(stages, func(a, b ExecutableStage) int { return cmp.Compare(a.Name, b.Name) })
	return stages, nil
}

func appendWorkflowRewinds(rewinds []string, def *process.ProcessDefinition, work map[string]bool, plan *WorkflowRangePlan, from string) []string {
	if plan != nil {
		prev := selectWorkflowPredecessor(def, work, plan, from)
		if prev != "" && slices.Contains(def.Transitions[from], prev) {
			rewinds = append(rewinds, prev)
		}
		return rewinds
	}
	// Full-workflow selection uses transition-map iteration. Any matching
	// predecessor is possible, even if the successful route never visited it.
	for candidate := range work {
		if isWorkPredecessor(def, work, candidate, from) {
			rewinds = append(rewinds, candidate)
		}
	}
	return rewinds
}
