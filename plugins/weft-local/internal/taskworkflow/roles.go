package taskworkflow

import (
	"fmt"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// StateIntents derives roles from actions, claim targets and design edges.
// Storage vocabulary belongs here, not in the runner or its wire protocol.
func StateIntents(def *process.ProcessDefinition) (map[string]model.TaskStatus, error) {
	if def == nil {
		return nil, fmt.Errorf("workflow definition unavailable: %w", model.ErrInvalid)
	}
	if err := process.ValidateStatusProjections(def, model.TaskStatuses()); err != nil {
		return nil, fmt.Errorf("invalid workflow projection: %v: %w", err, model.ErrInvalid)
	}
	intents := make(map[string]model.TaskStatus)
	assign := func(name string, intent model.TaskStatus) error {
		state, ok := def.States[name]
		if !ok {
			return fmt.Errorf("workflow role references missing state %q: %w", name, model.ErrInvalid)
		}
		if state.StatusProjection != "" {
			intent = model.TaskStatus(state.StatusProjection)
		}
		if state.Terminal {
			return fmt.Errorf("workflow role references terminal state %q: %w", name, model.ErrInvalid)
		}
		if old, ok := intents[name]; ok && old != intent {
			return fmt.Errorf("ambiguous workflow role for state %q: %w", name, model.ErrInvalid)
		}
		intents[name] = intent
		return nil
	}
	for name, state := range def.States {
		if state.StatusProjection == "" {
			continue
		}
		if err := assign(name, model.TaskStatus(state.StatusProjection)); err != nil {
			return nil, err
		}
	}
	for name, state := range def.States {
		if state.Terminal {
			continue
		}
		switch state.ExecutorAction {
		case "":
		case "design_review":
			gated := false
			for _, b := range def.GateBindings {
				if b.From == name && def.States[b.To].ExecutorAction == "" {
					gated = true
					if err := assign(b.To, model.TaskStatusReadyForImplementation); err != nil {
						return nil, err
					}
				}
			}
			if gated {
				if err := assign(name, model.TaskStatusDesignReady); err != nil {
					return nil, err
				}
			}
		case "design":
			if err := assign(name, model.TaskStatusNeedsDesign); err != nil {
				return nil, err
			}
		default:
			if err := assign(name, model.TaskStatusInProgress); err != nil {
				return nil, err
			}
		}
	}
	for _, state := range def.States {
		if state.ClaimTarget != "" && !def.States[state.ClaimTarget].Terminal && def.States[state.ClaimTarget].ExecutorAction == "" {
			if err := assign(state.ClaimTarget, model.TaskStatusClaimed); err != nil {
				return nil, err
			}
		}
	}
	for name, state := range def.States {
		if state.Terminal || state.ExecutorAction != "design" {
			continue
		}
		edgeFrom, edgeTo := "", ""
		for _, binding := range def.GateBindings {
			reachable := binding.From == name
			for _, next := range def.Transitions[name] {
				if next == binding.From && def.States[next].ExecutorAction == "" {
					reachable = true
				}
			}
			if !reachable {
				continue
			}
			if edgeFrom != "" && (edgeFrom != binding.From || edgeTo != binding.To) {
				return nil, fmt.Errorf("ambiguous design gate edges after state %q: %w", name, model.ErrInvalid)
			}
			edgeFrom, edgeTo = binding.From, binding.To
		}
		if edgeFrom == "" {
			// An ungated design state is legal: it keeps the design role assigned
			// above and derives no design_ready/ready_for_implementation intent.
			continue
		}
		if def.States[edgeFrom].ExecutorAction == "" {
			if err := assign(edgeFrom, model.TaskStatusDesignReady); err != nil {
				return nil, err
			}
		}
		if def.States[edgeTo].ExecutorAction == "" {
			if err := assign(edgeTo, model.TaskStatusReadyForImplementation); err != nil {
				return nil, err
			}
		}
	}
	return intents, nil
}
