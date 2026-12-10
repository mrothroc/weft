//go:build darwin || linux

package execproc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

func TestSignalStartedGroupSafety(t *testing.T) {
	for _, arm := range []string{"owned", "reaped", "no-attributes", "not-setpgid", "explicit-group", "pid-one"} {
		t.Run(arm, func(t *testing.T) {
			cmd := exec.Command("unused")
			cmd.Process = &os.Process{Pid: 123}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			switch arm {
			case "reaped":
				cmd.ProcessState = &os.ProcessState{}
			case "no-attributes":
				cmd.SysProcAttr = nil
			case "not-setpgid":
				cmd.SysProcAttr.Setpgid = false
			case "explicit-group":
				cmd.SysProcAttr.Pgid = 123
			case "pid-one":
				cmd.Process.Pid = 1
			}
			calls := 0
			owned, err := signalStartedGroup(cmd, func(pid int, signal syscall.Signal) error {
				calls++
				if pid != -123 || signal != syscall.SIGKILL {
					t.Fatalf("unsafe signal: %d %v", pid, signal)
				}
				return nil
			})
			if err != nil || owned != (arm == "owned") || calls != map[bool]int{false: 0, true: 1}[owned] {
				t.Fatalf("unsafe group ownership: owned=%v calls=%d err=%v", owned, calls, err)
			}
		})
	}
}

type failedLaunchProbe struct {
	captureErr error
	pid        int
	waitCensus bool
	calls      atomic.Int64
}

func (p *failedLaunchProbe) Capture(_ context.Context, pid int) (ProcessIdentity, error) {
	p.pid = pid
	if p.captureErr != nil {
		return ProcessIdentity{}, p.captureErr
	}
	return ProcessIdentity{}, errors.New("injected capture failure")
}
func (p *failedLaunchProbe) Census(ctx context.Context) ([]ProcessIdentity, error) {
	p.calls.Add(1)
	scope, ok := CensusScopeFromContext(ctx)
	if !ok || scope.Leader.PID != p.pid || scope.Leader.Group != p.pid {
		return nil, errors.New("lost failed-launch group scope")
	}
	if p.waitCensus {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, nil
}

// reapStartedCommand kills and reaps a still-unreaped test command so an early
// assertion failure cannot leak it. Group signals require a separate owned group.
func reapStartedCommand(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	t.Cleanup(func() {
		if cmd.Process == nil || cmd.Process.Pid <= 1 || cmd.ProcessState != nil {
			return
		}
		if cmd.SysProcAttr != nil && cmd.SysProcAttr.Setpgid && cmd.SysProcAttr.Pgid == 0 {
			if err := killOwnedTestGroup(cmd.Process.Pid); err != nil {
				t.Errorf("fixture group cleanup: %v", err)
				_ = cmd.Process.Kill()
			}
		} else {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})
}

func TestCaptureFailureStillPersistsEvidence(t *testing.T) {
	captureErr := errors.New("injected capture failure")
	observer := &deadlineEvidenceObserver{}
	probe := &failedLaunchProbe{captureErr: captureErr, waitCensus: true}
	ctx := WithProcessIdentityProbe(WithProcessObserver(t.Context(), observer), probe)
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	ConfigureCommand(cmd)
	reapStartedCommand(t, cmd)
	err := StartObserved(ctx, cmd)
	if !errors.Is(err, captureErr) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(observer.evidence.Reason, context.DeadlineExceeded.Error()) || probe.calls.Load() != 1 || observer.contextErr != nil || !observer.evidence.Joined || observer.evidence.DrainKnown {
		t.Fatalf("capture-failure evidence lost: %v ctx=%v census=%d evidence=%+v", err, observer.contextErr, probe.calls.Load(), observer.evidence)
	}
}

func TestCaptureFailureWithoutOwnGroup(t *testing.T) {
	captureErr := errors.New("injected capture failure")
	observer := &deadlineEvidenceObserver{}
	probe := &failedLaunchProbe{captureErr: captureErr}
	ctx := WithProcessIdentityProbe(WithProcessObserver(t.Context(), observer), probe)
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	reapStartedCommand(t, cmd)
	err := StartObserved(ctx, cmd)
	if !errors.Is(err, captureErr) || probe.calls.Load() != 0 || observer.evidence.DrainKnown || !observer.evidence.Joined {
		t.Fatalf("unowned group inferred drain: %v census=%d evidence=%+v", err, probe.calls.Load(), observer.evidence)
	}
}

func TestStartObservedSignalsGroupBeforeWait(t *testing.T) {
	injected := errors.New("injected capture failure")
	observer := &deadlineEvidenceObserver{}
	probe := &failedLaunchProbe{captureErr: injected}
	ctx := WithProcessIdentityProbe(WithProcessObserver(t.Context(), observer), probe)
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	ConfigureCommand(cmd)
	// Exercise failure containment itself, without an earlier signal from Cancel.
	cmd.Cancel = nil
	reapStartedCommand(t, cmd)
	calls := 0
	err := startObserved(ctx, cmd, func(cmd *exec.Cmd) (bool, error) {
		return signalStartedGroup(cmd, func(pid int, signal syscall.Signal) error {
			if cmd.Process == nil || cmd.Process.Pid <= 1 {
				return errors.New("unsafe signal fixture pid")
			}
			calls++
			if cmd.ProcessState != nil {
				t.Error("group signal ran after Wait reaped the leader")
				return errors.New("leader already reaped")
			}
			if pid != -cmd.Process.Pid || signal != syscall.SIGKILL {
				t.Errorf("unexpected group signal: pid=%d signal=%v", pid, signal)
				return errors.New("unsafe signal target")
			}
			if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
				t.Errorf("leader absent at group signal: %v", err)
				return err
			}
			return syscall.Kill(pid, signal)
		})
	})
	if calls != 1 {
		t.Fatalf("group signal must precede Wait: hook called %d times, want 1; reaped=%v", calls, cmd.ProcessState != nil)
	}
	if !errors.Is(err, injected) || !observer.evidence.Joined || observer.evidence.DrainKnown {
		t.Fatalf("capture failure/evidence lost: %v evidence=%+v", err, observer.evidence)
	}
}

func killOwnedTestGroup(pid int) error {
	if pid <= 1 {
		return errors.New("unsafe test group pid")
	}
	group, err := syscall.Getpgid(pid)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	if err != nil {
		return err
	}
	if group != pid || group == syscall.Getpgrp() {
		return fmt.Errorf("refusing test group kill: pid %d pgid %d", pid, group)
	}
	err = syscall.Kill(-pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}
