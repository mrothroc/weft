//go:build !unix

package e2eutil

import "os/exec"

// configureWatchdog is a no-op on platforms without process sessions. The
// watchdog still runs and reaps recorded groups, but without Setsid it may share
// a group with the test binary; the platform limitation is reported by
// processGroupKill returning errProcessGroupsUnsupported, not silently claimed.
func configureWatchdog(_ *exec.Cmd) {}
