package executor

import "wefthq.dev/weft/core/gate"

// State returns the current execution phase, not the outcome. Cleanup sets
// StateCleanup for success, handled failure and timeout whenever it runs.
// Human-blocking escalations preserve the workspace and end at StateReport.
// Cancellation and recovery (including refused reports) may also skip cleanup.
// Inspect Run's returned error to distinguish outcomes; never infer success
// from StateCleanup or from the last phase reached.
func (r *RunnerRuntime) State() RunnerState {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.state
}

// GateHistory returns a copy of all gate run results across all attempts.
func (r *RunnerRuntime) GateHistory() []gate.RunResult {
	r.mu.RLock()
	defer r.mu.RUnlock()
	history := make([]gate.RunResult, len(r.gateHistory))
	copy(history, r.gateHistory)
	return history
}

// OnTransition registers a callback invoked on every state transition.
func (r *RunnerRuntime) OnTransition(fn TransitionFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onTransition = fn
}

// transition moves the state machine to the next state and notifies
// the registered callback.
func (r *RunnerRuntime) transition(to RunnerState) {
	r.mu.Lock()
	from := r.state
	r.state = to
	fn := r.onTransition
	r.mu.Unlock()

	if fn != nil {
		fn(from, to)
	}
}

// TerminalReceipt observes the finalizer's selected and acknowledged operation.
func (r *RunnerRuntime) TerminalReceipt() TerminalReceipt {
	if r.finalizer == nil {
		return TerminalReceipt{}
	}
	return r.finalizer.Receipt()
}
