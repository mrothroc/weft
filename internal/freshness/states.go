package freshness

// State is the freshness verdict for a running binary. The set is closed.
type State string

const (
	// StateCurrent means the assessment affirmatively established currency:
	// either the build revision matches the source checkout, or the binary is an
	// affirmatively identified distribution build whose path was not replaced.
	StateCurrent State = "current"

	// StateDisabled means freshness enforcement was explicitly opted out of
	// (the disable environment variable). It is a verdict, not an error.
	StateDisabled State = "disabled"

	// StateStale means the binary is affirmatively behind: it was replaced on
	// disk after startup, or its build revision differs from the source revision.
	StateStale State = "stale"

	// StateUnverifiable means currency could not be established. It is distinct
	// from stale and from current: "cannot evaluate" is not "nothing to
	// evaluate" and is never treated as a pass.
	StateUnverifiable State = "unverifiable"
)

// AllStates returns the canonical, ordered list of every State. The returned
// slice is a fresh allocation each call so callers may safely mutate it.
func AllStates() []State {
	return []State{StateCurrent, StateDisabled, StateStale, StateUnverifiable}
}
