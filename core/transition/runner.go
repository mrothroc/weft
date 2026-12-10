// Package transition provides a synchronous transition-gate hook for callers
// that need to evaluate process-bound gates at handler time.
//
// This package is a peer to the agent-driven workflow runner, not a
// replacement for it. It exists for call sites (release-update handlers,
// auto-transitioners, anything else operating on a state transition outside
// the agent-workflow loop) that already know the process definition and
// need to ask whether a specific state transition should be allowed against
// a supplied piece of gate evidence.
//
// The package is deliberately small and decoupled:
//
//   - Callers load the process definition themselves. transition.Run
//     accepts a *process.ProcessDefinition rather than reading YAML, so
//     callers can cache definitions and avoid re-parsing per call.
//   - Callers pass the gates as a map of name → GateFunc. The transition
//     package does not reach into a gate registry. This keeps the package
//     domain-free and avoids coupling to any specific registry shape (weft
//     has both internal/process.GateRegistry and core/gate.GateFamily;
//     callers pick the one that fits their use case).
//   - The API is entity-agnostic. Transitions are expressed as state names
//     (strings); the package does not know about tasks, releases, designs,
//     or any other entity-specific concept.
package transition

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

// GateFunc evaluates a single bound gate against the supplied evidence and
// returns its per-gate outcome. The signature is exactly gate.Gate.Check,
// so a Gate implementation can be registered directly as a method value
// (gates[name] = g.Check). Implementations are responsible for any
// input-shape validation; if the evidence shape is wrong, return a
// non-nil error.
//
// Run aggregates the per-gate results across all gates bound to the
// matched transition into a gate.RunResult.
type GateFunc func(ctx context.Context, evidence gate.StageOutput) (gate.GateResult, error)

// ErrGateNotFound is returned when a process definition binds a gate name
// to a transition but the caller did not provide that gate in the gates
// map. This is a fatal configuration error (binding references a gate
// nobody registered), distinct from a gate that ran and failed.
var ErrGateNotFound = errors.New("transition: gate name in binding not provided by caller")

// Run evaluates the gates bound to the (from, to) transition in def
// against the supplied evidence.
//
// Resolution rules:
//   - Walk def.GateBindings looking for entries whose From == from and
//     To == to. Bound gates run in YAML order (the order they appear in
//     def.GateBindings).
//   - If no binding matches the transition, Run returns Accepted=true with
//     no violations. An unbinded transition is an explicit declaration
//     that no gate applies; it is not an error.
//   - If a binding names a gate that is not in the gates map, Run returns
//     ErrGateNotFound wrapped with the offending name. Misconfigured
//     bindings should never silently succeed.
//
// Per-gate errors (returned by a GateFunc) abort the run and are returned
// to the caller. A gate's "your evidence has violations" outcome is
// expressed via the per-gate gate.GateResult, not via error. The runner
// aggregates those into the returned gate.RunResult using gate.RunResult.Merge
// so transition aggregation stays equivalent to gate.GateRunner aggregation.
//
// The returned gate.RunResult maps per-gate Passed to aggregate Accepted,
// populates Results in binding order, stamps an empty GateName from the
// binding name, and copies Stage from evidence.Stage. GateFamilyName remains
// empty because transitions bind gates by name without a gate family.
func Run(ctx context.Context, def *process.ProcessDefinition, from, to string, evidence gate.StageOutput, gates map[string]GateFunc) (gate.RunResult, error) {
	if def == nil {
		return gate.RunResult{}, errors.New("transition.Run: process definition is nil")
	}

	bound := boundGates(def, from, to)
	if len(bound) == 0 {
		// Unbinded transition — explicit pass.
		return gate.RunResult{Accepted: true, Stage: evidence.Stage}, nil
	}

	out := gate.RunResult{Accepted: true, Stage: evidence.Stage}
	for _, name := range bound {
		fn, ok := gates[name]
		if !ok {
			return gate.RunResult{}, fmt.Errorf("%w: %q (transition %s -> %s)", ErrGateNotFound, name, from, to)
		}
		gateRes, err := fn(ctx, evidence)
		if err != nil {
			return gate.RunResult{}, fmt.Errorf("transition.Run: gate %q failed to execute: %w", name, err)
		}
		if gateRes.GateName == "" {
			gateRes.GateName = name
		}
		out.Merge(gateRes)
	}
	return out, nil
}

// BoundGates returns the names of gates bound to the (from, to) transition
// in def, in the YAML order they appear in def.GateBindings. Exposed so
// callers can inspect bindings without invoking the gates (useful for
// pre-flight checks and tests).
func BoundGates(def *process.ProcessDefinition, from, to string) []string {
	if def == nil {
		return nil
	}
	return boundGates(def, from, to)
}

// boundGates is the internal matching helper. Both Run and BoundGates use
// this to ensure they cannot drift in their interpretation of GateBindings.
func boundGates(def *process.ProcessDefinition, from, to string) []string {
	var names []string
	for _, b := range def.GateBindings {
		if b.From == from && b.To == to {
			names = append(names, b.Gate)
		}
	}
	return names
}
