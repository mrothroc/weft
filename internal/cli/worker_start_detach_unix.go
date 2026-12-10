//go:build darwin || linux

package cli

import "syscall"

// detachSysProcAttr returns the SysProcAttr that daemonizes a spawned worker:
// Setsid puts the child in a new session with no controlling terminal, so it
// survives the parent's terminal closing (a real background daemon, the `-d`
// contract). On non-unix platforms detachSysProcAttr returns nil (see
// worker_start_detach_other.go) and the worker still starts, just without
// session detachment.
func detachSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
