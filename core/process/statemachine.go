package process

import "sort"

// StatusConfig defines status values and transition rules for a StateMachine.
// It is decoupled from any specific domain model, allowing the StateMachine
// to work with arbitrary string status values (software delivery, data pipelines, etc.).
type StatusConfig struct {
	// States is the set of valid status values.
	States []string

	// Transitions maps each status to the statuses it can transition to.
	Transitions map[string][]string

	// Universal lists statuses reachable from every non-terminal status.
	Universal []string

	// Terminal lists states that must not receive implicit outbound edges from
	// Universal. Explicit transitions remain authoritative, allowing a process
	// to model deliberate reopen/retry paths from a terminal state.
	Terminal []string
}

// StateMachine provides O(1) transition validation for a set of status values
// and transition rules. It pre-computes the set of valid edges from explicit
// transitions and universal transitions at construction time. Pure logic, no
// side effects.
type StateMachine struct {
	edges      map[edge]bool
	states     map[string]bool
	stateNames []string
}

type edge struct {
	from, to string
}

// NewStateMachineFromConfig creates a StateMachine from a StatusConfig.
// This is the primary constructor, accepting generic status values and
// transition rules without any dependency on domain-specific types.
func NewStateMachineFromConfig(cfg StatusConfig) *StateMachine {
	sm := &StateMachine{
		edges:  make(map[edge]bool),
		states: make(map[string]bool, len(cfg.States)),
	}

	// Index all known states.
	for _, name := range cfg.States {
		if sm.states[name] {
			continue
		}
		sm.states[name] = true
		sm.stateNames = append(sm.stateNames, name)
	}
	sort.Strings(sm.stateNames)

	// Add explicit transitions.
	for from, targets := range cfg.Transitions {
		for _, to := range targets {
			sm.edges[edge{from, to}] = true
		}
	}

	// Add universal transitions: every state can reach each universal target.
	terminal := make(map[string]bool, len(cfg.Terminal))
	for _, name := range cfg.Terminal {
		terminal[name] = true
	}
	for _, to := range cfg.Universal {
		for name := range sm.states {
			if terminal[name] {
				continue
			}
			sm.edges[edge{name, to}] = true
		}
	}

	return sm
}

// NewStateMachine creates a StateMachine from a ProcessDefinition.
// It extracts a StatusConfig from the definition and delegates to
// NewStateMachineFromConfig. Existing callers are fully supported.
func NewStateMachine(def *ProcessDefinition) *StateMachine {
	if def == nil {
		return NewStateMachineFromConfig(StatusConfig{})
	}

	states := make([]string, 0, len(def.States))
	terminals := make([]string, 0)
	for name, state := range def.States {
		states = append(states, name)
		if state.Terminal {
			terminals = append(terminals, name)
		}
	}

	return NewStateMachineFromConfig(StatusConfig{
		States:      states,
		Transitions: def.Transitions,
		Universal:   def.Universal,
		Terminal:    terminals,
	})
}

// IsValidState reports whether name is a declared state.
func (sm *StateMachine) IsValidState(name string) bool {
	return sm.states[name]
}

// IsLegalTransition reports whether a transition from one state to another is
// allowed. It returns false for same-state transitions (from == to) and for
// transitions involving unknown states.
func (sm *StateMachine) IsLegalTransition(from, to string) bool {
	if from == to {
		return false
	}
	if !sm.IsValidState(from) || !sm.IsValidState(to) {
		return false
	}
	return sm.edges[edge{from, to}]
}

// States returns the declared state set in deterministic order.
func (sm *StateMachine) States() []string {
	return append([]string(nil), sm.stateNames...)
}
