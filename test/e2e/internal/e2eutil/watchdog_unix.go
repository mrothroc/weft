//go:build unix

package e2eutil

import (
	"os/exec"
	"syscall"
)

// configureWatchdog detaches the watchdog into its own session so it is not
// killed by a signal aimed at the test binary's process group (e.g. a
// `go test -timeout` SIGQUIT to the group) before it can reap.
func configureWatchdog(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
