//go:build unix

package e2eutil

import (
	"fmt"
	"os/exec"
	"syscall"
)

// configureProcessGroup starts cmd in its own process group so StopProcessGroup
// can address the whole descendant tree with a single negative-pid signal.
func configureProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func processGroupTerminate(pgid int) error { return signalGroup(pgid, syscall.SIGTERM) }
func processGroupKill(pgid int) error      { return signalGroup(pgid, syscall.SIGKILL) }

// signalGroup signals every live process in pgid, tolerating ESRCH (the group
// is already gone, which is success for a stop). A pgid <= 1 is refused:
// kill(-0, sig) signals the caller's own group (the test binary) and
// kill(-1, sig) signals every process the user may signal.
func signalGroup(pgid int, sig syscall.Signal) error {
	if pgid <= 1 {
		return fmt.Errorf("refusing to signal process group %d", pgid)
	}
	if err := syscall.Kill(-pgid, sig); err != nil {
		if err == syscall.ESRCH {
			return nil
		}
		return err
	}
	return nil
}

// processGroupAlive reports whether pgid still holds a process that can RUN.
//
// Two traps make the obvious one-line implementation wrong:
//
//   - A grandchild reparented to launchd/init keeps the group id it inherited,
//     so the group stays signallable after the leader is gone. That is the case
//     this check must catch, and kill(-pgid, 0) catches it.
//   - A ZOMBIE (exited, not yet reaped by its parent) also keeps its pgid and
//     also answers kill(-pgid, 0) successfully — measured on macOS: a
//     killed-but-unreaped child sits in the table as `state=ZN command=<defunct>`
//     and kill(pid, 0) reports it alive. A zombie cannot run, write, or hold a
//     pipe open, so counting it as a survivor would report a process that has
//     demonstrably exited.
//
// So the kill probe is the cheap fast path, and any remaining member is
// classified through the process table: only a non-zombie counts. A process
// table we cannot read is treated as ALIVE (fail closed): the caller then times
// out and reports an unevaluable stop rather than a false success.
func processGroupAlive(pgid int) bool {
	return processGroupAliveWith(pgid, probeProcessGroupAlive)
}
func probeProcessGroupAlive(pgid int) bool {
	if pgid <= 1 {
		return false
	}
	if err := syscall.Kill(-pgid, 0); err != nil && err != syscall.EPERM {
		return false
	}
	table, err := processTable()
	if err != nil {
		return true
	}
	for _, info := range table {
		if info.pgid == pgid && !info.zombie() {
			return true
		}
	}
	return false
}

// pidAlive reports whether a single pid is a live, running process. Like
// processGroupAlive it excludes zombies; a pid absent from the table is gone.
// An unreadable table is treated as ALIVE (fail closed), so a caller asking
// "did this pid survive?" goes on to a check that can report the failure
// instead of reading the probe's blindness as "it exited".
func pidAlive(pid int) bool {
	table, err := processTable()
	if err != nil {
		return true
	}
	info, ok := table[pid]
	return ok && !info.zombie()
}

// processTable snapshots every process via ps, keyed by pid.
func processTable() (map[int]processInfo, error) {
	// Full command lines (not comm) so a caller can identify a fixture process
	// by the path it was launched with, which is stable across descendants, and
	// the state column so zombies are not mistaken for survivors.
	out, err := exec.Command("ps", "-axo", "pid=,ppid=,pgid=,state=,command=").Output() // #nosec G204 -- fixed argv, no user input.
	if err != nil {
		return nil, err
	}
	return parseProcessTable(out)
}
