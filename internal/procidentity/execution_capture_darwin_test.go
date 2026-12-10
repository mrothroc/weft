//go:build darwin

package procidentity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

func waitCaptureZombie(ctx context.Context, pid int) (*unix.KinfoProc, error) {
	if pid <= 1 {
		return nil, errors.New("unsafe zombie fixture pid")
	}
	events, err := watchDarwinProcess(pid)
	if err != nil && !vanishedDarwinWatch(err) {
		return nil, err
	}
	if events != nil {
		defer func() { _ = events.Close() }()
	}
	for {
		kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
		if err != nil || kp.Proc.P_stat == darwinSZOMB {
			return kp, err
		}
		if events == nil {
			// Watch registration can disappear before the kernel publishes SZOMB.
			timer := time.NewTimer(5 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
			continue
		}
		if err := events.Wait(ctx, true); err != nil {
			return nil, err
		}
	}
}

func TestStartObservedArgsEIOExitedBeforeCapture(t *testing.T) {
	for _, errno := range []error{unix.EIO, unix.ESRCH} {
		t.Run(errno.Error(), func(t *testing.T) {
			cmd, ready, release := captureCommand(t, false)
			observer := &captureObserver{}
			var birth string
			watches := 0
			probe := captureProbe{census: (ExecutionProbe{}).Census}
			probe.capture = func(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
				if pid <= 1 {
					return execproc.ProcessIdentity{}, errors.New("unsafe capture fixture pid")
				}
				if _, err := ready.ReadString('\n'); err != nil {
					return execproc.ProcessIdentity{}, err
				}
				live, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
				if err != nil {
					return execproc.ProcessIdentity{}, err
				}
				started, err := darwinStart(pid, live)
				if err != nil {
					return execproc.ProcessIdentity{}, err
				}
				birth = timefmt.Format(started)
				_ = release.Close()
				if _, err := waitCaptureZombie(ctx, pid); err != nil {
					return execproc.ProcessIdentity{}, err
				}
				reader := systemDarwinReader()
				read := reader.kinfo
				calls := 0
				reader.kinfo = func(pid int) (*unix.KinfoProc, error) {
					calls++
					if calls <= 2 {
						copy := *live
						return &copy, nil
					}
					return read(pid)
				}
				reader.args = func(int) ([]byte, error) { return nil, errno }
				return executionCaptureDarwin(ctx, pid, reader, func(pid int) (darwinEvents, error) {
					watches++
					return watchDarwinProcess(pid)
				})
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, observer), probe)
			if err := execproc.StartObserved(ctx, cmd); err != nil {
				t.Fatalf("exited owned child refused: %v; evidence=%+v watches=%d", err, observer.finished, watches)
			}
			if watches != 1 || observer.started.Birth != birth || observer.started.Group != cmd.Process.Pid || observer.started.ParentPID != os.Getpid() {
				t.Fatalf("lost coherent exit identity: %+v watches=%d", observer.started, watches)
			}
			if err := execproc.WaitObserved(ctx, cmd); err != nil {
				t.Fatal(err)
			}
			if !observer.finished.DrainKnown {
				t.Fatalf("child without survivors not drained: %+v", observer.finished)
			}
		})
	}
}

func TestStartObservedExitedLeaderRetainsLiveChild(t *testing.T) {
	cmd, ready, release := captureCommand(t, true)
	observer := &captureObserver{}
	var child execproc.ProcessIdentity
	cleanupCapturedTestTree(t, cmd, &child)
	probe := captureProbe{capture: func(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
		if pid <= 1 {
			return execproc.ProcessIdentity{}, errors.New("unsafe capture fixture pid")
		}
		line, err := ready.ReadString('\n')
		if err != nil {
			return execproc.ProcessIdentity{}, err
		}
		value := strings.TrimSpace(line)
		if value == "" {
			return execproc.ProcessIdentity{}, errors.New("empty child pid handshake")
		}
		childPID, err := strconv.Atoi(value)
		if err != nil {
			return execproc.ProcessIdentity{}, err
		}
		rows, err := (ExecutionProbe{}).Census(execproc.WithProcessCensusScope(ctx, execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: pid, Group: pid}}))
		if err != nil {
			return execproc.ProcessIdentity{}, err
		}
		for _, row := range rows {
			if row.PID == childPID {
				child = row
			}
		}
		if child.Birth == "" || child.ParentPID != pid || child.Group != pid || child.Zombie {
			return execproc.ProcessIdentity{}, fmt.Errorf("fork positive control: %+v leader=%d", child, pid)
		}
		_ = release.Close()
		if _, err := waitCaptureZombie(ctx, pid); err != nil {
			return execproc.ProcessIdentity{}, err
		}
		return (ExecutionProbe{}).Capture(ctx, pid)
	}, census: func(ctx context.Context) ([]execproc.ProcessIdentity, error) {
		scope, ok := execproc.CensusScopeFromContext(ctx)
		if !ok || scope.Leader.Group != cmd.Process.Pid {
			return nil, errors.New("exited leader group missing from scope")
		}
		return (ExecutionProbe{}).Census(ctx)
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, observer), probe)
	if err := execproc.StartObserved(ctx, cmd); err != nil {
		t.Fatalf("exited leader refused before tracking child: %v", err)
	}
	if err := execproc.WaitObserved(ctx, cmd); err == nil || !strings.HasPrefix(err.Error(), "owned process remains after join") || !strings.HasPrefix(observer.finished.Reason, "owned process remains after join") || !strings.Contains(observer.finished.Reason, fmt.Sprintf("pid %d", child.PID)) || !strings.Contains(observer.finished.Reason, child.Birth) {
		t.Fatalf("unexpected survivor failure: %v evidence=%+v", err, observer.finished)
	}
	found := false
	for _, row := range observer.finished.Owned {
		if row.PID == child.PID && row.Birth == child.Birth {
			found = true
		}
	}
	if !found || !observer.finished.Joined || observer.finished.DrainKnown {
		t.Fatalf("live child not reported: child=%+v evidence=%+v", child, observer.finished)
	}
	rows, err := (ExecutionProbe{}).Census(execproc.WithProcessCensusScope(ctx, execproc.ProcessCensusScope{Leader: observer.started}))
	if err != nil {
		t.Fatal(err)
	}
	for _, live := range rows {
		if live.PID == child.PID && live.Birth == child.Birth && !live.Zombie {
			return
		}
	}
	t.Fatalf("survivor control lost: %+v", child)
}

func ownedCaptureKinfo(t *testing.T) *unix.KinfoProc {
	t.Helper()
	self, err := unix.SysctlKinfoProc("kern.proc.pid", os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	kp := fixtureKinfo(2, darwinEXEC)
	kp.Proc.P_pid = 42
	kp.Eproc.Ppid = self.Proc.P_pid
	kp.Eproc.Pgid = 42
	kp.Eproc.Ucred.Uid = self.Eproc.Ucred.Uid
	return kp
}

func TestExecutionCaptureLifecycleEvidence(t *testing.T) {
	for _, arm := range []string{"zombie", "exiting", "gone", "gone-without-witness", "pre-exec-zombie", "SIDL", "changed-birth", "changed-credentials", "wrong-parent", "wrong-group", "wrong-pid", "invalid-birth", "cancelled", "argv-to-zombie", "live-SUGID", "SUGID-exit"} {
		t.Run(arm, func(t *testing.T) {
			before := ownedCaptureKinfo(t)
			after := *before
			after.Proc.P_stat = darwinSZOMB
			reader := fixtureReader(before)
			reader.effectiveUID = unix.Geteuid
			reads := 0
			reader.kinfo = func(int) (*unix.KinfoProc, error) {
				reads++
				if arm == "gone-without-witness" || (arm == "gone" && reads > 1) {
					return nil, unix.EIO
				}
				if reads == 1 {
					return before, nil
				}
				return &after, nil
			}
			reader.readError = func(_ int, err error) error { return errors.Join(ErrProcessGone, err) }
			reader.args = func(int) ([]byte, error) {
				if arm == "argv-to-zombie" || arm == "live-SUGID" {
					return []byte("\x01\x00\x00\x00/bin/child\x00"), nil
				}
				return nil, unix.EIO
			}
			switch arm {
			case "live-SUGID":
				before.Proc.P_flag |= darwinSUGID
				after = *before
			case "SUGID-exit":
				before.Proc.P_stat = darwinSZOMB
				before.Proc.P_flag |= darwinSUGID
			case "zombie":
				before.Proc.P_stat = darwinSZOMB
			case "exiting":
				before.Proc.P_flag |= darwinWEXIT
			case "pre-exec-zombie":
				before.Proc.P_stat = darwinSZOMB
				before.Proc.P_flag = 0
			case "SIDL":
				before.Proc.P_stat = darwinSIDL
			case "changed-birth":
				after.Proc.P_starttime.Usec++
			case "changed-credentials":
				after.Eproc.Ucred.Uid++
			case "wrong-parent":
				before.Proc.P_stat = darwinSZOMB
				before.Eproc.Ppid++
			case "wrong-group":
				before.Proc.P_stat = darwinSZOMB
				before.Eproc.Pgid++
			case "wrong-pid":
				before.Proc.P_stat = darwinSZOMB
				before.Proc.P_pid++
			case "invalid-birth":
				before.Proc.P_starttime.Sec = 0
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if arm == "cancelled" {
				cancel()
			}
			id, err := executionCaptureDarwin(ctx, 42, reader, func(int) (darwinEvents, error) { return nil, errors.New("unexpected lifecycle wait") })
			want := arm == "zombie" || arm == "exiting" || arm == "gone" || arm == "argv-to-zombie" || arm == "live-SUGID"
			if want {
				if err != nil || id.PID != 42 || id.Group != 42 || id.Birth == "" || id.Zombie != (arm == "zombie" || arm == "argv-to-zombie") {
					t.Fatalf("lost lifecycle witness: %+v %v", id, err)
				}
			} else if err == nil {
				t.Fatalf("accepted uncertain identity: %+v", id)
			}
		})
	}
}

func TestStartObservedExitedLeaderPreservesExitStatus(t *testing.T) {
	cmd, ready, release := captureCommand(t, false)
	cmd.Args[2] = "printf 'ready\\n' >&3; IFS= read -r release <&4; exit 7"
	observer := &captureObserver{}
	probe := captureProbe{capture: func(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
		if pid <= 1 {
			return execproc.ProcessIdentity{}, errors.New("unsafe capture fixture pid")
		}
		if _, err := ready.ReadString('\n'); err != nil {
			return execproc.ProcessIdentity{}, err
		}
		_ = release.Close()
		if _, err := waitCaptureZombie(ctx, pid); err != nil {
			return execproc.ProcessIdentity{}, err
		}
		return (ExecutionProbe{}).Capture(ctx, pid)
	}, census: (ExecutionProbe{}).Census}
	ctx := execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(t.Context(), observer), probe)
	if err := execproc.StartObserved(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	err := execproc.WaitObserved(ctx, cmd)
	if !errors.As(err, &exit) || exit.ExitCode() != 7 || !observer.finished.DrainKnown {
		t.Fatalf("exit status hidden: err=%v evidence=%+v", err, observer.finished)
	}
}

func TestEIOWithoutLifecycleFailsClosed(t *testing.T) {
	kp := fixtureKinfo(2, darwinEXEC)
	kp.Eproc.Ucred.Uid = 501
	reader := fixtureReader(kp)
	reads := 0
	reader.args = func(int) ([]byte, error) {
		reads++
		return nil, unix.EIO
	}
	events := &fixtureEvents{wait: func(context.Context, bool) error { return nil }}
	_, err := captureDarwin(t.Context(), 42, reader, func(int) (darwinEvents, error) { return events, nil })
	if err == nil || !errors.Is(err, unix.EIO) || reads != darwinArgsAttempts {
		t.Fatalf("unresolved live EIO accepted or allowance changed: err=%v reads=%d", err, reads)
	}
}
