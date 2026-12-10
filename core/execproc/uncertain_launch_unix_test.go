//go:build darwin || linux

package execproc

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type uncertainLaunchProbe struct {
	capture func(context.Context, int) (ProcessIdentity, error)
	census  func(context.Context) ([]ProcessIdentity, error)
}

func (p uncertainLaunchProbe) Capture(ctx context.Context, pid int) (ProcessIdentity, error) {
	return p.capture(ctx, pid)
}
func (p uncertainLaunchProbe) Census(ctx context.Context) ([]ProcessIdentity, error) {
	return p.census(ctx)
}

func TestUncertainLaunchCensusError(t *testing.T) {
	captureErr, censusErr := errors.New("capture failed"), errors.New("unverifiable cleanup row")
	observer := &deadlineEvidenceObserver{}
	probe := uncertainLaunchProbe{
		capture: func(context.Context, int) (ProcessIdentity, error) { return ProcessIdentity{}, captureErr },
		census:  func(context.Context) ([]ProcessIdentity, error) { return nil, censusErr },
	}
	ctx := WithProcessIdentityProbe(WithProcessObserver(t.Context(), observer), probe)
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	ConfigureCommand(cmd)
	err := StartObserved(ctx, cmd)
	if !errors.Is(err, captureErr) || !errors.Is(err, censusErr) || !strings.HasPrefix(observer.evidence.Reason, "launch identity uncertain") || !strings.Contains(observer.evidence.Reason, censusErr.Error()) {
		t.Fatalf("cleanup census error lost: err=%v reason=%q", err, observer.evidence.Reason)
	}
}

func TestUncertainLaunchRetainsZombieObligation(t *testing.T) {
	child := ProcessIdentity{PID: 42, ParentPID: 41, Group: 41, Birth: "child-birth", Nonce: "run-nonce"}
	zombie := child
	zombie.Zombie = true
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit 0")
	ConfigureCommand(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	child.ParentPID, child.Group = cmd.Process.Pid, cmd.Process.Pid
	zombie.ParentPID, zombie.Group = child.ParentPID, child.Group
	calls := 0
	probe := uncertainLaunchProbe{census: func(context.Context) ([]ProcessIdentity, error) {
		calls++
		if calls == 1 {
			return []ProcessIdentity{child}, nil
		}
		return []ProcessIdentity{zombie}, nil
	}}
	evidence, err := stopUncertainLaunch(t.Context(), cmd, probe, "run-nonce", ProcessIdentity{}, successfulTestGroup)
	if err != nil || len(evidence.Owned) != 1 {
		t.Fatalf("unresolved zombie identity lost: %+v err=%v", evidence, err)
	}
	// A zombie still holds its PID. Only complete absence retires an identity;
	// preserve the original capture metadata until then.
	if got := evidence.Owned[0]; got.PID != child.PID || got.Birth != child.Birth || got.Zombie {
		t.Fatalf("retained identity changed: %+v", got)
	}

	normal := exec.Command("/bin/sh", "-c", "exit 0")
	if err := normal.Start(); err != nil {
		t.Fatal(err)
	}
	observer := &deadlineEvidenceObserver{}
	done := make(chan struct{})
	close(done)
	tracked := &observedCommand{observer: observer, probe: probe, nonce: "run-nonce", leader: ProcessIdentity{PID: 41, Group: 41}, owned: map[int]ProcessIdentity{child.PID: child}, stop: func() {}, done: done}
	observedCommands.Store(normal, tracked)
	if err := WaitObserved(t.Context(), normal); err != nil {
		t.Fatal(err)
	}
	if len(observer.evidence.Owned) != 1 || observer.evidence.Owned[0] != child {
		t.Fatalf("WaitObserved residual roster differs: %+v", observer.evidence)
	}
}

func TestUncertainLaunchNonce(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit 0")
	ConfigureCommand(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	calls := 0
	probe := uncertainLaunchProbe{census: func(context.Context) ([]ProcessIdentity, error) {
		calls++
		return []ProcessIdentity{{PID: 42, ParentPID: cmd.Process.Pid, Group: cmd.Process.Pid, Birth: "child-birth", Zombie: calls > 1}}, nil
	}}
	evidence, err := stopUncertainLaunch(t.Context(), cmd, probe, "run-nonce", ProcessIdentity{}, successfulTestGroup)
	if err != nil || len(evidence.Owned) != 1 || evidence.Owned[0].Nonce != "run-nonce" {
		t.Fatalf("sampled identity lost nonce: %+v err=%v", evidence, err)
	}
}

func TestUncertainLaunchOwnedPIDBirthMatch(t *testing.T) {
	// A replacement PID outside the group must not be treated as the captured child.
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit 0")
	ConfigureCommand(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	calls := 0
	probe := uncertainLaunchProbe{census: func(context.Context) ([]ProcessIdentity, error) {
		calls++
		if calls == 1 {
			return []ProcessIdentity{{PID: 42, ParentPID: cmd.Process.Pid, Group: cmd.Process.Pid, Birth: "old"}}, nil
		}
		return []ProcessIdentity{{PID: 42, ParentPID: 1, Group: 42, Birth: "replacement"}}, nil
	}}
	evidence, err := stopUncertainLaunch(t.Context(), cmd, probe, "nonce", ProcessIdentity{}, successfulTestGroup)
	if err != nil || calls != 2 || strings.Contains(evidence.Reason, "pid 42") {
		t.Fatalf("replacement mistaken for survivor: %+v calls=%d err=%v", evidence, calls, err)
	}
}

func TestUncertainLaunchNilCommand(t *testing.T) {
	for _, arm := range []string{"nil-command", "nil-process"} {
		for _, path := range []string{"signal", "cleanup"} {
			t.Run(arm+"/"+path, func(t *testing.T) {
				defer func() {
					if got := recover(); got != nil {
						t.Errorf("nil launch input panicked: %v", got)
					}
				}()
				var cmd *exec.Cmd
				if arm == "nil-process" {
					cmd = exec.Command("unused")
				}
				if path == "signal" {
					signalled, err := signalStartedGroup(cmd, func(int, syscall.Signal) error { t.Error("nil input signalled"); return nil })
					if signalled || err == nil {
						t.Errorf("nil signal input must error: signalled=%v err=%v", signalled, err)
					}
				} else {
					evidence, err := stopUncertainLaunch(t.Context(), cmd, uncertainLaunchProbe{}, "nonce", ProcessIdentity{}, killStartedGroup)
					if err == nil || evidence.DrainKnown || evidence.Joined {
						t.Errorf("invalid launch not rejected: %+v err=%v", evidence, err)
					}
				}
			})
		}
	}
}

// Re-exec keeps setsid and pipe handshakes portable without requiring Perl.
func TestUncertainLaunchTreeHelper(t *testing.T) {
	role := os.Getenv("WEFT_UNCERTAIN_TREE_ROLE")
	if role == "" {
		return
	}
	files := []*os.File{os.NewFile(3, "ready"), os.NewFile(4, "release"), os.NewFile(5, "escaped"), os.NewFile(6, "hold")}
	if role == "leader" {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		child := exec.Command(executable, "-test.run=^TestUncertainLaunchTreeHelper$")
		child.Env = append(os.Environ(), "WEFT_UNCERTAIN_TREE_ROLE=child")
		child.ExtraFiles = files
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Run(); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := fmt.Fprintln(files[0], os.Getpid()); err != nil {
		t.Fatal(err)
	}
	var token [1]byte
	if _, err := files[1].Read(token[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := syscall.Setsid(); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(files[2], os.Getpid()); err != nil {
		t.Fatal(err)
	}
	if _, err := files[3].Read(token[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(files[2], "alive"); err != nil {
		t.Fatal(err)
	}
	if _, err := files[3].Read(token[:]); err != nil {
		t.Fatal(err)
	}
}

func TestUncertainLaunchEscapedSurvivor(t *testing.T) {
	ready, readyWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	releaseReader, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	escaped, escapedWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	holdReader, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	files := []*os.File{ready, readyWriter, releaseReader, release, escaped, escapedWriter, holdReader, hold}
	t.Cleanup(func() {
		for _, f := range files {
			_ = f.Close()
		}
	})
	for _, f := range []*os.File{ready, escaped} {
		if err := f.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	injected := errors.New("injected tree capture failure")
	observer := &deadlineEvidenceObserver{}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestUncertainLaunchTreeHelper$")
	cmd.Env = append(os.Environ(), "WEFT_UNCERTAIN_TREE_ROLE=leader")
	cmd.ExtraFiles = []*os.File{readyWriter, releaseReader, escapedWriter, holdReader}
	output, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = output.Close() })
	cmd.Stdout, cmd.Stderr = output, output
	ConfigureCommand(cmd)
	cmd.Cancel = nil
	reapStartedCommand(t, cmd)
	const childBirth = "pipe-proven-child"
	var childPID atomic.Int64
	var calls atomic.Int64
	var deadlineSeen atomic.Bool
	// The deadline-bound census is abandoned by the bounded caller, so the test
	// joins it explicitly before reading what it observed.
	deadlineReturned := make(chan struct{})
	var deadlineOnce sync.Once
	t.Cleanup(func() {
		pid := int(childPID.Load())
		if pid > 1 {
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				t.Errorf("escaped child cleanup: %v", err)
				return
			}
			waitTestProcessGone(t, pid)
		}
	})
	probe := uncertainLaunchProbe{capture: func(context.Context, int) (ProcessIdentity, error) {
		line, err := bufio.NewReader(ready).ReadString('\n')
		if err != nil {
			return ProcessIdentity{}, err
		}
		pid, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			return ProcessIdentity{}, err
		}
		childPID.Store(int64(pid))
		return ProcessIdentity{}, injected
	}, census: func(ctx context.Context) ([]ProcessIdentity, error) {
		calls.Add(1)
		pid := int(childPID.Load())
		if pid <= 1 {
			return nil, errors.New("unsafe child fixture pid")
		}
		group, err := syscall.Getpgid(pid)
		if err != nil {
			return nil, err
		}
		row := ProcessIdentity{PID: pid, ParentPID: cmd.Process.Pid, Group: group, Birth: childBirth}
		if calls.Load() == 1 {
			if group != cmd.Process.Pid {
				return nil, fmt.Errorf("child not initially owned: pgid %d", group)
			}
			if _, err := release.Write([]byte{1}); err != nil {
				return nil, err
			}
			line, err := bufio.NewReader(escaped).ReadString('\n')
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(line) != strconv.Itoa(pid) {
				return nil, errors.New("escape handshake mismatch")
			}
			if _, err := killStartedGroup(cmd); err != nil {
				return nil, err
			}
		} else {
			if group != pid {
				return nil, fmt.Errorf("child did not escape: pgid %d", group)
			}
			// After leader death ownership must come from captured PID+birth, not PPID.
			row.ParentPID = 1
			if _, ok := ctx.Deadline(); !ok {
				return nil, errors.New("missing cleanup deadline")
			}
			if calls.Load() > 2 {
				<-ctx.Done()
				deadlineSeen.Store(true)
				defer deadlineOnce.Do(func() { close(deadlineReturned) })
			}
		}
		return []ProcessIdentity{row}, nil
	}}
	ctx := WithProcessIdentityProbe(WithProcessObserver(t.Context(), observer), probe)
	// Defer the real group signal until the first sample has captured the child
	// and the escape handshake completes. The existing signal seam controls order.
	err = startObserved(ctx, cmd, func(*exec.Cmd) (bool, error) { return true, nil })
	select {
	case <-deadlineReturned:
	case <-time.After(3 * time.Second):
		t.Fatal("deadline-bound census never returned")
	}
	pid := int(childPID.Load())
	found := false
	for _, owned := range observer.evidence.Owned {
		if owned.PID == pid && owned.Birth == childBirth {
			found = true
		}
	}
	if !found {
		t.Errorf("escaped child's pid+birth missing from Owned: pid=%d birth=%s evidence=%+v", pid, childBirth, observer.evidence)
	}
	reason := observer.evidence.Reason
	if !errors.Is(err, injected) || !deadlineSeen.Load() || calls.Load() != 3 || !strings.Contains(reason, fmt.Sprintf("pid %d", pid)) || observer.evidence.DrainKnown || !observer.evidence.Joined {
		t.Errorf("escaped survivor lost at deadline: err=%v calls=%d deadline=%v evidence=%+v", err, calls.Load(), deadlineSeen.Load(), observer.evidence)
	}
	if _, err := hold.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(escaped).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "alive" {
		t.Fatalf("escaped survivor not live after cleanup: ack=%q err=%v", line, err)
	}
}

func waitTestProcessGone(t *testing.T, pid int) {
	t.Helper()
	if pid <= 1 {
		t.Errorf("unsafe cleanup confirmation pid %d", pid)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
	defer cancel()
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if err != nil {
			t.Errorf("child %d cleanup confirmation: %v", pid, err)
			return
		}
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			t.Errorf("child %d remains after cleanup: %v", pid, ctx.Err())
			return
		case <-timer.C:
		}
	}
}
