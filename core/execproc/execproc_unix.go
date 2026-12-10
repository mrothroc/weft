//go:build unix

package execproc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// ConfigureCommand starts the child in its own process group and replaces
// exec.CommandContext's default cancel behavior (kill the direct child only)
// with a SIGKILL of the entire group by default. EngineTermination opts into
// TERM/grace/KILL and requires StartObserved/WaitObserved to own the join.
//
// Rationale: shells routinely fork grandchildren (sh running "sleep 30" forks
// sleep) that inherit the stdout/stderr pipes. Killing only the direct child
// on timeout/cancel reparents those grandchildren to init with the pipes
// still open, so cmd.Wait — and therefore Run — blocks until the grandchild
// exits unless WaitDelay is set. Killing the group closes that class at the
// root: every descendant that stayed in the group dies with the child.
//
// This is deliberate production behavior, not just a test aid: real CLI
// executor children (claude/codex/opencode helpers and anything they spawn)
// die with the group on timeout/cancel instead of lingering as orphans.
// This group signal does not reach processes that leave the group. WaitDelay
// bounds their pipe teardown; observed execution can additionally stop captured
// descendants through the probe's optional identity-bound signal capability.
func ConfigureCommand(cmd *exec.Cmd, policies ...TerminationPolicy) {
	configureCommand(cmd, syscall.Kill, policies...)
}

func configureRunCommand(ctx context.Context, cmd *exec.Cmd, policy TerminationPolicy) {
	configureCommandContext(ctx, cmd, syscall.Kill, policy)
}

// signalGroup is injected only by tests so unsafe PID probes never signal the OS.
func configureCommand(cmd *exec.Cmd, signalGroup func(int, syscall.Signal) error, policies ...TerminationPolicy) {
	configureCommandContext(context.Background(), cmd, signalGroup, policies...)
}

func configureCommandContext(ctx context.Context, cmd *exec.Cmd, signalGroup func(int, syscall.Signal) error, policies ...TerminationPolicy) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pgid = 0 // This child owns its group; preserve unrelated attributes.
	if engineTerminationRequested(policies) {
		registerEngineTermination(ctx, cmd, func(phase terminationPhase) (bool, error) {
			signal := syscall.SIGTERM
			if phase == terminationKill {
				signal = syscall.SIGKILL
			}
			return signalStartedGroupPhase(cmd, signal, signalGroup)
		})
		return
	}
	registerImmediateTermination(cmd, func() (bool, error) {
		if cmd.Process == nil || cmd.Process.Pid <= 1 {
			return false, nil
		}
		// Kill the direct child if we cannot attribute its group or the group
		// send fails, including ESRCH.
		var groupErr error
		owned, err := signalUnreapedGroup(cmd, syscall.SIGKILL, immediateChildReaped, func(pid int, signal syscall.Signal) error {
			groupErr = signalGroup(pid, signal)
			return groupErr
		})
		if groupErr != nil || (!owned && err == nil) {
			return owned, cmd.Process.Kill()
		}
		return owned, err
	})
}

func immediateChildReaped(cmd *exec.Cmd) bool {
	// os/exec's context watcher can run concurrently with Wait writing
	// ProcessState. Query the synchronized Process state without delivering
	// a signal. After Wait, this returns ErrProcessDone without a syscall.
	return errors.Is(cmd.Process.Signal(syscall.Signal(0)), os.ErrProcessDone)
}

// ProcessGroupsSupported reports whether descendant cancellation is supported.
func ProcessGroupsSupported() bool { return true }

func killStartedGroup(cmd *exec.Cmd) (bool, error) {
	return signalStartedGroup(cmd, syscall.Kill)
}

func signalStartedGroup(cmd *exec.Cmd, signalGroup func(int, syscall.Signal) error) (bool, error) {
	return signalStartedGroupPhase(cmd, syscall.SIGKILL, signalGroup)
}

func signalStartedGroupPhase(cmd *exec.Cmd, signal syscall.Signal, signalGroup func(int, syscall.Signal) error) (bool, error) {
	owned, err := signalUnreapedGroup(cmd, signal, func(cmd *exec.Cmd) bool { return cmd.ProcessState != nil }, signalGroup)
	if !owned && errors.Is(err, os.ErrProcessDone) {
		return false, nil
	}
	return owned, err
}

func signalUnreapedGroup(cmd *exec.Cmd, signal syscall.Signal, reaped func(*exec.Cmd) bool, signalGroup func(int, syscall.Signal) error) (bool, error) {
	if cmd == nil || cmd.Process == nil {
		return false, errors.New("group signal requires a started command")
	}
	if cmd.Process.Pid <= 1 {
		return false, nil
	}
	if reaped(cmd) {
		return false, os.ErrProcessDone
	}
	// Setpgid with Pgid 0 establishes pgid == pid. Only signal before Wait:
	// the unreaped direct child pins that PID, preventing a recycled group target.
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid || cmd.SysProcAttr.Pgid != 0 {
		return false, nil
	}
	return signalProcessGroup(cmd.Process.Pid, signal, signalGroup)
}
