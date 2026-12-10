package e2eutil

import (
	"fmt"
	"strings"
)

func processGroupAliveWith(pgid int, probe func(int) bool) bool {
	if pgid <= 1 {
		return false
	}
	return probe(pgid)
}

// WithoutEnv returns a child environment without the named setting.
func WithoutEnv(env []string, name string) []string {
	out := make([]string, 0, len(env))
	for _, pair := range env {
		if !strings.HasPrefix(pair, name+"=") {
			out = append(out, pair)
		}
	}
	return out
}

func validateOwnedID(kind string, id int) error {
	if id <= 1 {
		return fmt.Errorf("refusing unsafe %s %d: must be greater than 1", kind, id)
	}
	return nil
}

// Caller holds tree.mu. Validate the entire accumulator before any ownership
// mutation or signal so a corrupt entry cannot cause partial unsafe cleanup.
func (tree *OwnedProcessTree) validateOwnedState() error {
	if tree == nil {
		return fmt.Errorf("nil owned process tree")
	}
	if err := validateOwnedID("root PID", tree.root); err != nil {
		return err
	}
	for pid, entry := range tree.identities {
		if err := validateOwnedID("owned PID", pid); err != nil {
			return err
		}
		if err := validateOwnedID("identity PID", entry.PID); err != nil {
			return err
		}
		if pid != entry.PID {
			return fmt.Errorf("owned PID %d disagrees with identity PID %d", pid, entry.PID)
		}
	}
	for group := range tree.groups {
		if err := validateOwnedID("owned process group", group); err != nil {
			return err
		}
	}
	return nil
}
