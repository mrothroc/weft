package e2eutil

import (
	"fmt"

	"wefthq.dev/weft/internal/procidentity"
)

// ProbeDescendantStart reads the birth identity used to compare a descendant
// across exec or shutdown. A plain pre-exec state supplies birth evidence
// for that PID without supplying an executable identity.
func ProbeDescendantStart(pid int) (procidentity.Identity, error) {
	identity, err := procidentity.Probe(pid)
	if err != nil {
		state, ok := err.(*procidentity.ProcessStateError)
		if !ok || state.Kind != procidentity.ErrProcessNotExec || state.Cause != nil ||
			state.PID != pid || state.Identity.StartedAt.IsZero() {
			return procidentity.Identity{}, err
		}
		identity = state.Identity
	}
	return procidentity.Identity{StartedAt: identity.StartedAt}, nil
}

// SameProcessStart ignores executable/command text, which can change during exec
// without PID reuse. Missing start identity is uncertainty, never proof of exit.
func SameProcessStart(observed, live procidentity.Identity) (bool, error) {
	if observed.StartedAt.IsZero() || live.StartedAt.IsZero() {
		return false, fmt.Errorf("missing captured or current process start identity")
	}
	return (procidentity.Identity{StartedAt: observed.StartedAt}).Matches(procidentity.Identity{StartedAt: live.StartedAt}), nil
}
