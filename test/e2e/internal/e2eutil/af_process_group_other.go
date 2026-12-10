//go:build !unix

package e2eutil

import (
	"os/exec"
)

// Process groups are a Unix concept. On other platforms the fixture is stopped
// by killing the direct child only; descendants are NOT covered and this file
// says so rather than pretending the guarantee holds. StopProcessGroup reports
// the limitation through errProcessGroupsUnsupported.

func configureProcessGroup(_ *exec.Cmd) {}

func processGroupTerminate(pgid int) error {
	_ = pgid
	return errProcessGroupsUnsupported
}

func processGroupKill(pgid int) error {
	_ = pgid
	return errProcessGroupsUnsupported
}

func processGroupAlive(_ int) bool { return false }

func pidAlive(_ int) bool { return false }

func processTable() (map[int]processInfo, error) {
	return nil, errProcessGroupsUnsupported
}
