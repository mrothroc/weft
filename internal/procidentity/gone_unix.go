//go:build darwin || linux

package procidentity

import (
	"errors"
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// processGone reports whether pid has DEFINITIVELY no live process, using the
// POSIX existence probe kill(pid, 0): ESRCH ("no such process") means gone,
// while nil (exists) or EPERM (exists but not signallable by us) mean the
// process is still there. Any other errno is treated as NOT gone, so the caller
// stays fail-closed.
//
// This is the single source of the gone/not-gone decision on unix. It
// deliberately does not key off the platform read-path errno: a missing PID
// does not surface as ESRCH through the identity reads (darwin returns EIO from
// an empty sysctl buffer; a linux zombie yields ENOENT on /proc/<pid>/exe while
// the PID still exists), so kill(pid, 0) is the reliable, portable arbiter.
//
// A zombie (not-yet-reaped) process still holds its PID, so kill(pid, 0)
// returns nil for it — correctly NOT gone, so stop leaves its entry rather than
// pruning a PID that cannot yet be reused.
func processGone(pid int) bool {
	return errors.Is(censusExistence(pid), ErrProcessGone)
}

// goneOrErr upgrades a Linux probe read failure to ErrProcessGone only when pid
// is definitively absent. Darwin uses the same processGone predicate for absent
// kinfo reads, but separately classifies kernel-proven exited/exiting/pre-exec
// states. Those states never become the prunable ErrProcessGone sentinel.
func goneOrErr(pid int, readErr error) error {
	if processGone(pid) {
		return fmt.Errorf("procidentity: pid %d: %w", pid, ErrProcessGone)
	}
	return readErr
}

func censusExistence(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("procidentity: pid %d: %w", pid, ErrProcessUnverifiable)
	}
	err := unix.Kill(pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return errors.Join(ErrProcessGone, err)
	}
	return err
}
