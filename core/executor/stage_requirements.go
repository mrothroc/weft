package executor

import (
	"errors"

	"wefthq.dev/weft/core/process"
)

// ArtifactHookRequired is the artifact view of the shared stage classifier.
// Settings alone require the staged runner, but do not require an artifact hook.
func ArtifactHookRequired(state process.State) bool {
	_, capability, _ := stageRequirement(state)
	return capability == "artifact_hooks_v1"
}

// RequiredAdmissionStages returns entry and the executable part of a uniquely
// selected forward corridor. End is an arrival boundary, except when it is also
// entry. Ambiguity and other non-definition graph refusals defer to stage entry.
// ForwardCorridor alone owns graph analysis, including revision back-edges.
func RequiredAdmissionStages(def *process.ProcessDefinition, start, end string) ([]process.State, error) {
	if def == nil {
		return nil, &process.ForwardCorridorError{Reason: process.ForwardCorridorInvalidDefinition, Entry: start, End: end}
	}
	if start == "" {
		start = def.Initial
	}
	if end == "" {
		if terminals := def.TerminalStates(); len(terminals) > 0 {
			end = terminals[0]
		}
	}
	corridor, err := process.ForwardCorridor(def, start, end)
	var refusal *process.ForwardCorridorError
	if errors.As(err, &refusal) && refusal.Reason == process.ForwardCorridorInvalidDefinition {
		return nil, err
	}
	state := def.States[start]
	state.Name = start
	stages := []process.State{state}
	for _, name := range corridor {
		if name == start || name == end {
			continue
		}
		state := def.States[name]
		state.Name = name
		stages = append(stages, state)
	}
	return stages, nil
}
