package plugin

import (
	"errors"
	"fmt"
)

// DaemonRestartRequirement is the structural error behaviour consumed by daemon
// surfaces. Neutral consumers can match this method without importing plugin.
type DaemonRestartRequirement interface {
	DaemonRestartRequired() bool
}

// DaemonBindingsChangedError is the latched refusal shared by daemon surfaces
// when their pinned component bindings change.
type DaemonBindingsChangedError struct{ Surface, OldOwner, NewOwner, Reason string }

// DaemonRestartRequired exposes the restart latch to consumers without a
// dependency on plugin routing. Wrappers preserve this behaviour via errors.As.
func (*DaemonBindingsChangedError) DaemonRestartRequired() bool { return true }

func (e *DaemonBindingsChangedError) Error() string {
	return fmt.Sprintf("daemon dependencies changed: surface %s; old owner %s; new owner %s; %s; restart the daemon", e.Surface, ownerLabel(e.OldOwner), ownerLabel(e.NewOwner), e.Reason)
}

func ownerLabel(name string) string {
	if name == "" {
		return "<none>"
	}
	return name
}

// IsDaemonRestartRequired reports the error's daemon-restart decision,
// including when the error is wrapped.
func IsDaemonRestartRequired(err error) bool {
	var restart DaemonRestartRequirement
	return errors.As(err, &restart) && restart.DaemonRestartRequired()
}
