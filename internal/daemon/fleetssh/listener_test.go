//go:build darwin || linux

package fleetssh

import (
	"fmt"
	"slices"
)

func checkListenerOwnership(sshdPID, port, coordinatorPID, peerPID int) error {
	ports, err := listeningPorts(sshdPID)
	if err != nil {
		return fmt.Errorf("observe sshd listener positive control: %w", err)
	}
	if !slices.Contains(ports, port) {
		return fmt.Errorf("sshd positive control did not own its loopback listener on port %d", port)
	}
	for _, process := range []struct {
		role string
		pid  int
	}{{"coordinator", coordinatorPID}, {"peer", peerPID}} {
		ports, err := listeningPorts(process.pid)
		if err != nil {
			return fmt.Errorf("incomplete %s listener observation: %w", process.role, err)
		}
		if len(ports) != 0 {
			return fmt.Errorf("%s PID %d owns listening TCP ports %v", process.role, process.pid, ports)
		}
	}
	return nil
}
