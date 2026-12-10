package procidentity

import (
	"context"
	"errors"
)

func captureWithWait(ctx context.Context, pid int, probe func(int) (Identity, error), wait func(context.Context) error) (Identity, error) {
	var exiting error
	var exitingStart Identity
	for {
		identity, err := probe(pid)
		if errors.Is(err, ErrProcessExiting) {
			if exiting == nil {
				var state *ProcessStateError
				if errors.As(err, &state) {
					exitingStart = Identity{StartedAt: state.Identity.StartedAt}
				}
			}
			exiting = err
		} else {
			// A definitive answer stands even if the bound expires now, but only
			// for the process that was exiting: a PID reaped and reused within
			// one wait carries another start time. Gone needs no identity.
			if exiting != nil && !errors.Is(err, ErrProcessGone) {
				started := identity
				var state *ProcessStateError
				if errors.As(err, &state) {
					started = state.Identity
				}
				if err == nil || errors.Is(err, ErrProcessExited) {
					if !exitingStart.Matches(Identity{StartedAt: started.StartedAt}) {
						return Identity{}, &ReadError{PID: pid, Op: "capture exiting process", Err: errors.Join(exiting, errors.New("start time changed while the process exited"))}
					}
				}
			}
			return identity, err
		}
		if err := wait(ctx); err != nil {
			return Identity{}, errors.Join(exiting, err)
		}
		if err := ctx.Err(); err != nil {
			return Identity{}, errors.Join(exiting, err)
		}
	}
}
