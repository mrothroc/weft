package service

import (
	"context"
	"maps"
	"slices"

	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/taskworkflow"
)

// ValidatedProcessDefinition is the ONLY carrier the start-state mapping
// accepts. The type name is exported because Go forbids naming another
// package's unexported type in a function signature, but its state is
// unexported and NO constructor accepts a definition: a caller outside this
// package can hold one, pass it, and read it — never mint one from a pointer it
// already has, and never reach the definition inside it to mutate.
//
// # WHY IT EXISTS
//
// mapWorkflowStartState's dead reachability deletion (and isUsableEntry's
// premise) rest on every definition having gone through core/process
// validation. That premise used to be prose: a future test could hand-build a
// coreprocess.ProcessDefinition{} literal, or mutate a *ProcessDefinition
// returned by ParseAndValidate, and the mapping would silently run against an
// invalid graph while staying green. This type makes the premise a compile-time
// requirement, and the copy-on-return accessors below close the sibling defect:
// the lookup CACHES a definition and used to hand the same mutable pointer to
// every caller, so post-return mutation poisoned the cache for all of them.
type ValidatedProcessDefinition struct {
	def *coreprocess.ProcessDefinition
}

// Empty reports a carrier with no definition. Both a nil pointer and a zero
// value (ValidatedProcessDefinition{}, which any package can write) count: the
// accessors answer them with zero values instead of dereferencing nil.
func (v *ValidatedProcessDefinition) Empty() bool {
	return v == nil || v.def == nil
}

// ParseValidatedProcess parses and validates YAML through core/process and
// returns the carrier. It is one of the two sanctioned constructors; the other
// is the tiered loader inside WorkflowProcessDefinitionLookup.load. Both
// validate before a carrier exists, so a pre-validation pointer is never an
// input.
func ParseValidatedProcess(data []byte, source string) (*ValidatedProcessDefinition, error) {
	def, err := coreprocess.ParseAndValidate(data, source)
	if err != nil {
		return nil, err
	}
	return &ValidatedProcessDefinition{def: def}, nil
}

// LoadValidatedProcess loads a definition through core/process's tiered loader
// (project file, then provider, then embedded default) and returns the carrier
// for the validated result. It is the loader-path constructor: the plugin's
// WorkflowProcessDefinitionLookup calls it, and it is exported so a test can
// obtain a carrier for a bundled definition without standing up a lookup.
func LoadValidatedProcess(ctx context.Context, projectRoot, processName string, provider coreprocess.ProcessProvider) (*ValidatedProcessDefinition, error) {
	def, err := taskworkflow.Load(ctx, projectRoot, processName, provider)
	if err != nil {
		return nil, err
	}
	return &ValidatedProcessDefinition{def: def}, nil
}

// Name is the resolved definition's name. It is the identity the mapping
// reports on the wire, and the name compared against the host's enqueued
// process.
func (v *ValidatedProcessDefinition) Name() string {
	if v.Empty() {
		return ""
	}
	return v.def.Name
}

// Initial is the definition's declared initial state, read by mapping rule 3.
func (v *ValidatedProcessDefinition) Initial() string {
	if v.Empty() {
		return ""
	}
	return v.def.Initial
}

// State returns the declared state named name, if any. State is a value type,
// so this hands out a copy and is safe for point lookups by the mapping.
func (v *ValidatedProcessDefinition) State(name string) (coreprocess.State, bool) {
	if v.Empty() {
		return coreprocess.State{}, false
	}
	state, ok := v.def.States[name]
	return state, ok
}

// States returns a COPY of the state set. Callers may iterate and mutate the
// result freely: the carrier's own map is never exposed.
func (v *ValidatedProcessDefinition) States() map[string]coreprocess.State {
	if v.Empty() {
		return nil
	}
	return maps.Clone(v.def.States)
}

// Transitions returns a COPY of the transition map, each target slice cloned.
func (v *ValidatedProcessDefinition) Transitions() map[string][]string {
	if v.Empty() {
		return nil
	}
	out := make(map[string][]string, len(v.def.Transitions))
	for from, tos := range v.def.Transitions {
		out[from] = slices.Clone(tos)
	}
	return out
}

// Universal returns a COPY of the universal transition targets.
func (v *ValidatedProcessDefinition) Universal() []string {
	if v.Empty() {
		return nil
	}
	return slices.Clone(v.def.Universal)
}

// WorkStates returns the states carrying an explicit executor_action, derived
// from a copy of the state set. The classification rule is core/process's
// (State.ExecutorAction is the only signal); it is not restated here.
func (v *ValidatedProcessDefinition) WorkStates() map[string]bool {
	if v.Empty() {
		return nil
	}
	return v.DefinitionCopy().WorkStates()
}

// TerminalStates returns the classified terminal states (success-like first),
// derived from a copy of the state set. Ordering and kind come from
// core/process's own method, so the neutral metadata rules live in one place.
func (v *ValidatedProcessDefinition) TerminalStates() []string {
	if v.Empty() {
		return nil
	}
	return v.DefinitionCopy().TerminalStates()
}

// DefinitionCopy returns a DEEP copy of the wrapped definition. It is exported
// because a copy is safe by construction: it shares NOTHING with the carrier, so
// handing it to a caller (or to core/process package functions, which take a
// *ProcessDefinition) cannot mutate or poison the carrier. The mapping uses it
// for the package functions, and ProcessDefinitionForTask uses it to keep
// returning the legacy type without returning the cached pointee.
//
// Every reference-typed field is cloned — States, Transitions (each target
// slice), Universal, Gates (each Deterministic, Stochastic and Dimensions), Hints, GateBindings,
// Preconditions, Escalations — so NOTHING is shared with the carrier. A shallow
// copy would be enough for the mapping, which reads only States/Initial/
// Transitions/Universal, but isolating every field means a caller mutating the
// returned definition cannot poison the cache through ANY field. The value
// types (strings, bools, ints, ProcessParams) copy by assignment.
func (v *ValidatedProcessDefinition) DefinitionCopy() *coreprocess.ProcessDefinition {
	if v.Empty() {
		return nil
	}
	d := *v.def

	d.States = maps.Clone(v.def.States)
	d.Transitions = make(map[string][]string, len(v.def.Transitions))
	for from, tos := range v.def.Transitions {
		d.Transitions[from] = slices.Clone(tos)
	}
	d.Universal = slices.Clone(v.def.Universal)
	d.GateBindings = slices.Clone(v.def.GateBindings)
	for i := range d.GateBindings {
		d.GateBindings[i].Options = slices.Clone(d.GateBindings[i].Options)
	}
	d.Preconditions = slices.Clone(v.def.Preconditions)
	d.Escalations = slices.Clone(v.def.Escalations)
	d.Hints = maps.Clone(v.def.Hints)
	if v.def.Gates != nil {
		d.Gates = make(map[string]coreprocess.GateConfig, len(v.def.Gates))
		for name, cfg := range v.def.Gates {
			cfg.Deterministic = slices.Clone(cfg.Deterministic)
			cfg.Stochastic = slices.Clone(cfg.Stochastic)
			cfg.Dimensions = maps.Clone(cfg.Dimensions)
			d.Gates[name] = cfg
		}
	}

	return &d
}
