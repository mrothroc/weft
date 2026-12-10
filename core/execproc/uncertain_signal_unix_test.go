//go:build darwin || linux

package execproc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// successfulTestGroup isolates synthetic census fixtures from OS exit timing.
// Their configured Cancel still performs real group cleanup.
func successfulTestGroup(cmd *exec.Cmd) (bool, error) {
	return signalStartedGroup(cmd, func(int, syscall.Signal) error { return nil })
}

func refusedTestGroup(cmd *exec.Cmd) (bool, error) {
	return signalStartedGroup(cmd, func(int, syscall.Signal) error { return syscall.EPERM })
}

func uncertainSignalCommand(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit 0")
	ConfigureCommand(cmd)
	cmd.Cancel = nil
	reapStartedCommand(t, cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd
}

func TestUncertainLaunchSignalRefusedProvenQuiescent(t *testing.T) {
	for _, arm := range []string{"zombie-only", "complete-absence"} {
		t.Run(arm, func(t *testing.T) {
			cmd := uncertainSignalCommand(t)
			signals, censuses := 0, 0
			probe := uncertainLaunchProbe{census: func(ctx context.Context) ([]ProcessIdentity, error) {
				censuses++
				scope, ok := CensusScopeFromContext(ctx)
				if signals != 1 || cmd.ProcessState != nil || ctx.Err() != nil || !ok || scope.Leader.PID != cmd.Process.Pid || scope.Leader.Group != cmd.Process.Pid {
					return nil, errors.New("census did not follow pinned group refusal")
				}
				if arm == "complete-absence" {
					return nil, nil
				}
				return []ProcessIdentity{{PID: cmd.Process.Pid, Group: cmd.Process.Pid, Birth: "controlled-birth", Zombie: true}}, nil
			}}
			evidence, err := stopUncertainLaunch(t.Context(), cmd, probe, "refusal-nonce", ProcessIdentity{}, func(cmd *exec.Cmd) (bool, error) {
				signals++
				return refusedTestGroup(cmd)
			})
			if err != nil {
				t.Fatalf("proven quiescent refusal remained a hard error: %v", err)
			}
			if signals != 1 || censuses != 1 || !evidence.Joined || evidence.DrainKnown || evidence.Nonce != "refusal-nonce" || evidence.Reason != "launch identity uncertain" {
				t.Fatalf("unsafe quiescent evidence: signals=%d censuses=%d evidence=%+v", signals, censuses, evidence)
			}
			if arm == "zombie-only" && (len(evidence.Owned) != 1 || evidence.Owned[0].Birth != "controlled-birth" || !evidence.Owned[0].Zombie) {
				t.Fatalf("zombie obligation lost: %+v", evidence)
			}
		})
	}
}

func TestUncertainLaunchSignalRefusedControls(t *testing.T) {
	censusFailure := errors.New("incomplete census")
	otherFailure := errors.New("independent signal failure")
	for _, arm := range []string{"census-error", "partial-error", "uncertainty", "joined-error", "joined-refusal", "wrapped-error", "other-error"} {
		t.Run(arm, func(t *testing.T) {
			cmd := uncertainSignalCommand(t)
			probe := uncertainLaunchProbe{census: func(context.Context) ([]ProcessIdentity, error) {
				row := ProcessIdentity{PID: cmd.Process.Pid, Group: cmd.Process.Pid, Birth: "first", Zombie: true}
				switch arm {
				case "census-error":
					return nil, censusFailure
				case "partial-error":
					return []ProcessIdentity{row}, censusFailure
				case "uncertainty":
					conflict := row
					conflict.Birth = "conflicting"
					return []ProcessIdentity{row, conflict}, nil
				default:
					return nil, nil
				}
			}}
			killGroup := func(cmd *exec.Cmd) (bool, error) {
				if arm == "joined-refusal" {
					owned, refused := refusedTestGroup(cmd)
					return owned, errors.Join(refused, otherFailure)
				}
				return signalStartedGroup(cmd, func(int, syscall.Signal) error {
					switch arm {
					case "joined-error":
						return errors.Join(syscall.EPERM, otherFailure)
					case "wrapped-error":
						return fmt.Errorf("wrapped refusal: %w", syscall.EPERM)
					case "other-error":
						return otherFailure
					default:
						return syscall.EPERM
					}
				})
			}
			evidence, err := stopUncertainLaunch(t.Context(), cmd, probe, "control", ProcessIdentity{}, killGroup)
			if arm != "other-error" && !errors.Is(err, syscall.EPERM) {
				t.Fatalf("unproven refusal lost: arm=%s err=%v", arm, err)
			}
			if (arm == "joined-error" || arm == "joined-refusal" || arm == "other-error") && !errors.Is(err, otherFailure) {
				t.Fatalf("independent signal error lost: %v", err)
			}
			if (arm == "census-error" || arm == "partial-error") && !errors.Is(err, censusFailure) {
				t.Fatalf("census failure lost: %v", err)
			}
			if !evidence.Joined || evidence.DrainKnown {
				t.Fatalf("unsafe refused evidence: %+v", evidence)
			}
		})
	}
}

func TestUncertainLaunchSignalRefusedLiveThenAbsent(t *testing.T) {
	input, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close(); _ = release.Close() })
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "printf ready; read value")
	cmd.Stdin = input
	ready, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	readyPipe, ok := ready.(*os.File)
	if !ok {
		t.Fatal("stdout pipe is not a file")
	}
	if err := readyPipe.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	ConfigureCommand(cmd)
	// Prevent direct-child fallback from manufacturing the first absence proof.
	cmd.Cancel = func() error { return nil }
	reapStartedCommand(t, cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var token [5]byte
	if _, err := io.ReadFull(ready, token[:]); err != nil || string(token[:]) != "ready" {
		t.Fatalf("live fixture handshake: %q %v", token, err)
	}
	calls := 0
	probe := uncertainLaunchProbe{census: func(context.Context) ([]ProcessIdentity, error) {
		calls++
		if calls == 1 {
			return []ProcessIdentity{{PID: cmd.Process.Pid, Group: cmd.Process.Pid, Birth: "held-child"}}, nil
		}
		// Release the fixture; this controlled second sample models absence.
		if err := release.Close(); err != nil {
			return nil, err
		}
		return nil, nil
	}}
	evidence, err := stopUncertainLaunch(t.Context(), cmd, probe, "live", ProcessIdentity{}, refusedTestGroup)
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("live first census refusal erased by later absence: %v", err)
	}
	if calls != 2 || !evidence.Joined || evidence.DrainKnown {
		t.Fatalf("live refusal cleanup changed: calls=%d evidence=%+v", calls, evidence)
	}
}

func TestUncertainLaunchRealZombieGroupRefusal(t *testing.T) {
	cmd := uncertainSignalCommand(t)
	// The program only exits, without forking. Until Wait, its pinned PID and
	// confirmed zombie state describe the entire group created by this test.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		output, err := exec.CommandContext(ctx, "/bin/ps", "-p", strconv.Itoa(cmd.Process.Pid), "-o", "pid=,ppid=,pgid=,stat=").Output()
		if err != nil {
			t.Fatalf("inspect unreaped child: %v", err)
		}
		fields := strings.Fields(string(output))
		if len(fields) == 4 && fields[0] == strconv.Itoa(cmd.Process.Pid) && fields[1] == strconv.Itoa(os.Getpid()) && fields[2] == fields[0] && strings.HasPrefix(fields[3], "Z") {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("child did not become an unreaped zombie: %q", output)
		case <-time.After(time.Millisecond):
		}
	}
	signalled := false
	probe := uncertainLaunchProbe{census: func(ctx context.Context) ([]ProcessIdentity, error) {
		scope, ok := CensusScopeFromContext(ctx)
		if !signalled || !ok || scope.Leader.PID != cmd.Process.Pid || cmd.ProcessState != nil {
			return nil, errors.New("lost real zombie group pin or signal order")
		}
		return []ProcessIdentity{{PID: cmd.Process.Pid, ParentPID: os.Getpid(), Group: cmd.Process.Pid, Birth: "pinned-exited-child", Zombie: true}}, nil
	}}
	var signalErr error
	evidence, err := stopUncertainLaunch(ctx, cmd, probe, "real-zombie", ProcessIdentity{}, func(cmd *exec.Cmd) (bool, error) {
		owned, got := killStartedGroup(cmd)
		signalled, signalErr = true, got
		return owned, got
	})
	if runtime.GOOS == "darwin" && !errors.Is(signalErr, syscall.EPERM) {
		t.Fatalf("real Darwin zombie signal errno = %v, want EPERM", signalErr)
	}
	t.Logf("real %s zombie group signal: %v", runtime.GOOS, signalErr)
	if err != nil {
		t.Fatalf("real zombie group refusal remained a hard error: %v", err)
	}
	if !evidence.Joined || evidence.DrainKnown || len(evidence.Owned) != 1 || !evidence.Owned[0].Zombie {
		t.Fatalf("unsafe real zombie evidence: %+v", evidence)
	}
}

// refusedStartObserver retains the receipt while injecting a Started failure.
type refusedStartObserver struct {
	deadlineEvidenceObserver
	startedErr error
}

func (o *refusedStartObserver) Started(context.Context, ProcessIdentity) error { return o.startedErr }

func TestUncertainLaunchSignalRefusedStartObserved(t *testing.T) {
	for _, arm := range []string{"capture", "started"} {
		t.Run(arm, func(t *testing.T) {
			launchErr := errors.New("launch persistence refused")
			observer := &refusedStartObserver{}
			if arm == "started" {
				observer.startedErr = launchErr
			}
			var cmd *exec.Cmd
			probe := uncertainLaunchProbe{
				capture: func(_ context.Context, pid int) (ProcessIdentity, error) {
					if arm == "capture" {
						return ProcessIdentity{}, launchErr
					}
					return ProcessIdentity{PID: pid, Group: pid, Birth: "controlled"}, nil
				},
				census: func(context.Context) ([]ProcessIdentity, error) {
					return []ProcessIdentity{{PID: cmd.Process.Pid, Group: cmd.Process.Pid, Birth: "controlled", Zombie: true}}, nil
				},
			}
			ctx := WithProcessIdentityProbe(WithProcessObserver(t.Context(), observer), probe)
			cmd = exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
			ConfigureCommand(cmd)
			cmd.Cancel = nil
			reapStartedCommand(t, cmd)
			err := startObserved(ctx, cmd, refusedTestGroup)
			if !errors.Is(err, launchErr) || errors.Is(err, syscall.EPERM) {
				t.Fatalf("start failure classification changed: %v", err)
			}
			if !observer.evidence.Joined || observer.evidence.DrainKnown || observer.contextErr != nil {
				t.Fatalf("start failure evidence lost: %+v ctx=%v", observer.evidence, observer.contextErr)
			}
		})
	}
}
