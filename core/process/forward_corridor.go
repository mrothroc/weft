package process

import (
	"fmt"
	"slices"
)

// ForwardCorridorReason identifies a graph refusal independently of its caller.
type ForwardCorridorReason string

const (
	ForwardCorridorInvalidDefinition ForwardCorridorReason = "invalid_definition"
	ForwardCorridorEndpointUnknown   ForwardCorridorReason = "endpoint_unknown"
	ForwardCorridorSameEndpoint      ForwardCorridorReason = "same_endpoint"
	ForwardCorridorNotContiguous     ForwardCorridorReason = "not_contiguous"
	ForwardCorridorInverted          ForwardCorridorReason = "inverted"
	ForwardCorridorAmbiguous         ForwardCorridorReason = "ambiguous"
)

// ForwardCorridorError names the endpoints and the reason no corridor was selected.
type ForwardCorridorError struct {
	Reason     ForwardCorridorReason
	Entry, End string
}

func (e *ForwardCorridorError) Error() string {
	return fmt.Sprintf("forward corridor %q..%q: %s", e.Entry, e.End, e.Reason)
}

// ForwardCorridor returns the unique forward path from entry to end, including
// both endpoints, without mutating def. It analyzes declared Transitions only;
// Universal emergency exits do not create forward shortcuts.
//
// An edge is excluded as a back-edge when its target dominates its source from the
// initial state, or when the target declares the source as its ClaimTarget. A
// declared claim-return edge closes the claim loop (for example claimed ->
// needs_design) instead of offering a second forward route; the claim acquisition
// edge in the other direction remains available. A cycle alone is not a back-edge.
// Dominance is reflexive, so a reachable self-loop is a back-edge. Only states
// reachable from def.Initial participate: edges from unreachable states are outside
// the analyzed graph, not classified as back-edges. Unreachable endpoints return
// not_contiguous.
//
// Initial is the sole root; extra roots are not inferred. A nil definition or an
// undeclared Initial returns invalid_definition instead of analyzing outgoing
// edges from an undeclared root. The former worker implementation did not enforce
// this precondition. Validated definitions are unaffected.
//
// After back-edge removal, a cycle on a route from entry to end or multiple
// distinct forward paths returns ambiguous; slice order never breaks a tie.
// Duplicate declarations of the same edge count once. A reverse-only path returns
// inverted. Terminal and escalation metadata do not affect graph selection;
// callers impose their execution-boundary policy. End is an arrival boundary,
// so its outgoing edges do not extend the returned corridor.
func ForwardCorridor(def *ProcessDefinition, entry, end string) ([]string, error) {
	fail := func(reason ForwardCorridorReason) ([]string, error) {
		return nil, &ForwardCorridorError{Reason: reason, Entry: entry, End: end}
	}
	if def == nil {
		return fail(ForwardCorridorInvalidDefinition)
	}
	if _, ok := def.States[def.Initial]; !ok {
		return fail(ForwardCorridorInvalidDefinition)
	}
	if _, ok := def.States[entry]; !ok {
		return fail(ForwardCorridorEndpointUnknown)
	}
	if _, ok := def.States[end]; !ok {
		return fail(ForwardCorridorEndpointUnknown)
	}
	if entry == end {
		return fail(ForwardCorridorSameEndpoint)
	}
	reachable := corridorReachable(def.Transitions, def.Initial)
	if !reachable[entry] || !reachable[end] {
		return fail(ForwardCorridorNotContiguous)
	}
	dominators := corridorDominators(def, reachable)
	forward := map[string][]string{}
	for from, targets := range def.Transitions {
		for _, to := range targets {
			if !reachable[from] || !reachable[to] || dominators[from][to] || corridorClaimReturn(def, from, to) {
				continue
			}
			if !slices.Contains(forward[from], to) {
				forward[from] = append(forward[from], to)
			}
		}
	}
	if !corridorReachable(forward, entry)[end] {
		if corridorReachable(forward, end)[entry] {
			return fail(ForwardCorridorInverted)
		}
		return fail(ForwardCorridorNotContiguous)
	}
	// Only cycles and alternatives on routes between these endpoints matter.
	reverse := map[string][]string{}
	for from, targets := range forward {
		for _, to := range targets {
			reverse[to] = append(reverse[to], from)
		}
	}
	relevant := corridorReachable(reverse, end)
	active := map[string]bool{}
	memo := map[string]int{}
	var visit func(string) int
	visit = func(s string) int {
		if active[s] {
			return 2
		}
		if n, ok := memo[s]; ok {
			return n
		}
		if s == end {
			return 1
		}
		active[s] = true
		n := 0
		for _, to := range forward[s] {
			if relevant[to] {
				n += visit(to)
				if n >= 2 {
					n = 2
					break
				}
			}
		}
		active[s] = false
		memo[s] = n
		return n
	}
	if visit(entry) != 1 {
		return fail(ForwardCorridorAmbiguous)
	}
	path := []string{entry}
	for current := entry; current != end; {
		next := ""
		for _, to := range forward[current] {
			if relevant[to] {
				next = to
				break
			}
		}
		if next == "" {
			return fail(ForwardCorridorNotContiguous)
		}
		path = append(path, next)
		current = next
	}
	return path, nil
}

// corridorClaimReturn reports whether to is a claimable state that declares from
// as the state a claim moves it into. Such an edge returns from a working state to
// its owning claimable stage; it is a loop edge, not a forward branch.
func corridorClaimReturn(def *ProcessDefinition, from, to string) bool {
	target, ok := def.States[to]
	return ok && target.Claimable && target.ClaimTarget == from
}

func corridorReachable(edges map[string][]string, start string) map[string]bool {
	seen := map[string]bool{}
	pending := []string{start}
	for len(pending) > 0 {
		s := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[s] {
			continue
		}
		seen[s] = true
		pending = append(pending, edges[s]...)
	}
	return seen
}
func corridorDominators(def *ProcessDefinition, reachable map[string]bool) map[string]map[string]bool {
	dom := map[string]map[string]bool{}
	predecessors := map[string][]string{}
	for from, targets := range def.Transitions {
		if reachable[from] {
			for _, to := range targets {
				predecessors[to] = append(predecessors[to], from)
			}
		}
	}
	for s := range reachable {
		dom[s] = map[string]bool{}
		for t := range reachable {
			if s != def.Initial || s == t {
				dom[s][t] = true
			}
		}
	}
	changed := true
	for changed {
		changed = false
		for s := range reachable {
			if s == def.Initial {
				continue
			}
			next := map[string]bool{s: true}
			for t := range reachable {
				if t == s {
					continue
				}
				all := len(predecessors[s]) > 0
				for _, p := range predecessors[s] {
					if !dom[p][t] {
						all = false
						break
					}
				}
				if all {
					next[t] = true
				}
			}
			if len(next) != len(dom[s]) {
				changed = true
			} else {
				for t := range next {
					if !dom[s][t] {
						changed = true
						break
					}
				}
			}
			dom[s] = next
		}
	}
	return dom
}
