package workflowstate

import "fmt"

// completionProjection follows the structural storage contract in types.go.
// An unknown source is deliberately invalid fixture input, not a defined state.
func completionProjection(d *Definition, name string) string {
	var state *State
	for i := range d.States {
		if d.States[i].Name == name {
			state = &d.States[i]
			break
		}
	}
	if state == nil {
		return name
	}
	if state.StatusProjection != "" {
		return state.StatusProjection
	}
	if state.StorageProjection != "" {
		return state.StorageProjection
	}
	switch state.Name {
	case "claimed", "needs_design", "design_ready", "ready_for_implementation", "in_progress":
		return state.Name
	}
	if !state.Terminal {
		if state.ExecutorAction == "design" {
			return "needs_design"
		}
		if state.ExecutorAction != "" {
			return "in_progress"
		}
		for _, entry := range d.States {
			if entry.Claimable && entry.ClaimTarget == state.Name {
				return "claimed"
			}
		}
		for _, gate := range d.Gates {
			if gate.Check != "design_review" {
				continue
			}
			if gate.From == state.Name {
				return "design_ready"
			}
			if gate.To == state.Name {
				return "ready_for_implementation"
			}
		}
	} else {
		switch state.TerminalKind {
		case "success":
			return "completed"
		case "failure":
			return "cancelled"
		}
	}
	if !state.Terminal && (state.Name == d.Initial || state.Claimable) {
		return "todo"
	}
	panic(fmt.Sprintf("workflowstate: state %q has no structural storage role; declare StorageProjection", name))
}
