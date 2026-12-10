//go:build unix

package execproc

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// signalOnNewline is an io.Writer that closes ch the first time a newline is
// observed. The test uses it as a StdoutTee to learn, deterministically, that
// the script has forked its grandchild and flushed its PID before cancelling.
type signalOnNewline struct {
	once sync.Once
	ch   chan struct{}
}

func (s *signalOnNewline) Write(p []byte) (int, error) {
	if bytes.IndexByte(p, '\n') >= 0 {
		s.once.Do(func() { close(s.ch) })
	}
	return len(p), nil
}

// TestRunCancelKillsGrandchildProcessGroup is the regression test for the
// orphaned-grandchild pipe-hold class (R3 execproc group-kill fix, PR #608): sh
// backgrounds a 30s grandchild that inherits the stdout pipe, prints its PID,
// then blocks in wait. Before the process-group kill fix, cancellation killed
// only sh; the reparented grandchild kept the stdout pipe open and — with
// WaitDelay deliberately 0 — extended Run to the grandchild's full 30s
// lifetime. With Setpgid + negative-pid SIGKILL the whole group dies and Run
// returns promptly.
//
// Cancellation is synchronized on the PID line so the grandchild provably
// exists and holds the pipe before the kill fires (a fixed short Timeout can
// race sh's startup and kill it before the fork, making the old failure mode
// intermittent). Timeout expiry and parent cancel drive the same cmd.Cancel
// path, so this covers both; TestRunTimeout keeps the timeout-class timing
// contract.
func TestRunCancelKillsGrandchildProcessGroup(t *testing.T) {
	script := writeScript(t, "sleep 30 &\necho $!\nwait\n")

	sig := &signalOnNewline{ch: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-sig.ch:
		case <-time.After(20 * time.Second): // safety valve if the script misbehaves
		}
		cancel()
	}()

	start := time.Now()
	result := Run(ctx, Spec{
		Binary:    script,
		StdoutTee: sig,
		// WaitDelay intentionally 0: the group kill alone must release the
		// pipes. WaitDelay stays the backstop for group escapees only.
	})
	elapsed := time.Since(start)

	if result.Class != Cancelled {
		t.Fatalf("Class = %v, want Cancelled; err=%v", result.Class, result.Err)
	}
	// Cancel fires within milliseconds of the PID line; 10s is generous
	// scheduler slack yet far under the 30s the orphaned grandchild imposed.
	if elapsed > 10*time.Second {
		t.Fatalf("Run took %v, want under 10s; grandchild extended Wait past cancel", elapsed)
	}

	pidStr := strings.TrimSpace(result.Stdout)
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid <= 0 {
		t.Fatalf("grandchild PID not captured on stdout: %q", result.Stdout)
	}
	waitForProcessGone(t, pid, 2*time.Second)
}

// waitForProcessGone polls kill(pid, 0) until the process no longer exists,
// allowing a short grace period for init/launchd to reap the reparented
// (already SIGKILLed) grandchild.
func waitForProcessGone(t *testing.T, pid int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		err := syscall.Kill(pid, 0)
		if err == syscall.ESRCH {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("grandchild pid %d still alive %v after Run returned (kill -0 err=%v)", pid, within, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestConfigureCommandPreservesAttributes(t *testing.T) {
	cmd := exec.Command("unused")
	attrs := &syscall.SysProcAttr{Noctty: true, Pgid: 17}
	cmd.SysProcAttr = attrs
	ConfigureCommand(cmd)
	if cmd.SysProcAttr != attrs || !attrs.Noctty || !attrs.Setpgid || attrs.Pgid != 0 {
		t.Fatal("ConfigureCommand replaced existing process attributes")
	}
}
func TestConfigureCommandCancellationRejectsUnsafePID(t *testing.T) {
	if probe := os.Getenv("WEFT_CANCEL_PID_PROBE"); probe != "" {
		cmd := exec.Command("unused")
		ConfigureCommand(cmd)
		switch probe {
		case "one":
			cmd.Process = &os.Process{Pid: 1}
			// An isolated process group cannot contain kill(-1). The callback
			// never signals or returns an error (which could enter Process.Kill).
			configureCommand(cmd, func(pid int, _ syscall.Signal) error {
				t.Errorf("unsafe PID cancellation attempted signal %d", pid)
				return nil
			})
		case "zero":
			cmd.Process = &os.Process{Pid: 0}
		case "negative":
			cmd.Process = &os.Process{Pid: -os.Getpid()}
		}
		if err := cmd.Cancel(); err != nil {
			t.Fatalf("unsafe PID cancellation error: %v", err)
		}
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, probe := range []string{"one", "zero", "negative", "nil"} {
		t.Run(probe, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestConfigureCommandCancellationRejectsUnsafePID$")
			// Isolate the helper so kill(0) can never reach the parent test/agent group.
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			cmd.Env = append(os.Environ(), "WEFT_CANCEL_PID_PROBE="+probe)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("unsafe command cancellation killed helper or panicked: %v\n%s", err, out)
			}
		})
	}
}

func TestRunWaitDelayNonzeroExitRemainsExitError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, code := range []string{"7", "0"} {
		t.Run("exit-"+code, func(t *testing.T) {
			dir := t.TempDir()
			// The child announces readiness only after inheriting both output pipes.
			// Keep it alive well beyond WaitDelay, then explicitly kill it in cleanup.
			script := writeScript(t, `sh -c 'printf ready > "$1/ready"; exec sleep 30' sh "$1" &
pid=$!
printf '%s' "$pid" > "$1/pid"
while [ ! -f "$1/ready" ]; do sleep 0.01; done
printf '%s\n' "$pid"
printf 'pipe-held\n' >&2
exit "$2"
`)
			t.Cleanup(func() {
				data, err := os.ReadFile(filepath.Join(dir, "pid"))
				if err != nil {
					t.Errorf("read child PID for cleanup: %v", err)
					return
				}
				pid, err := strconv.Atoi(string(data))
				if err != nil || pid <= 1 {
					t.Errorf("invalid child PID: %q", data)
					return
				}
				if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
					t.Errorf("kill pipe-holding child: %v", err)
				}
			})
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			delay := 500 * time.Millisecond
			result := Run(ctx, Spec{Binary: script, Args: []string{dir, code}, WaitDelay: delay})
			if ctx.Err() != nil {
				t.Fatalf("Run reached safety deadline: %v", result.Err)
			}
			ready, err := os.ReadFile(filepath.Join(dir, "ready"))
			if err != nil || string(ready) != "ready" {
				t.Fatalf("child readiness not established: %q %v", ready, err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(result.Stdout))
			if err != nil || pid <= 1 {
				t.Fatalf("child PID missing: %q", result.Stdout)
			}
			if err := syscall.Kill(pid, 0); err != nil {
				t.Fatalf("pipe holder exited before WaitDelay returned: %v", err)
			}
			if result.Duration < delay || result.Duration > 5*time.Second {
				t.Errorf("Run duration = %v, want WaitDelay to bound pipe drain", result.Duration)
			}
			if result.Stderr != "pipe-held\n" {
				t.Errorf("stderr = %q, want marker", result.Stderr)
			}
			if code == "0" {
				if result.Class != Success || result.ExitCode != 0 || !errors.Is(result.Err, exec.ErrWaitDelay) {
					t.Fatalf("exit-zero control: class=%v code=%d err=%v", result.Class, result.ExitCode, result.Err)
				}
			} else {
				var exitErr *exec.ExitError
				if result.Class != ExitError || result.ExitCode != 7 || !errors.As(result.Err, &exitErr) || errors.Is(result.Err, exec.ErrWaitDelay) {
					t.Fatalf("nonzero exit lost to pipe delay: class=%v code=%d err=%v", result.Class, result.ExitCode, result.Err)
				}
			}
		})
	}
}

func TestTimeoutContextDefaultPreservesEvidence(t *testing.T) {
	parent := context.Background()
	ctx, cancel := TimeoutContext(parent, 300*time.Millisecond, nil)
	defer cancel()
	if _, ok := ctx.Deadline(); !ok {
		t.Fatal("default timeout has no real deadline")
	}
	stderr := newCaptureWriter(0)
	_, _ = stderr.Write([]byte("partial diagnostic\n"))
	<-ctx.Done()
	result := classifyResult(parent, ctx, 300*time.Millisecond, 0, newCaptureWriter(0), stderr, errors.New("signal: killed"))
	if result.Class != Timeout || !errors.Is(result.Err, context.DeadlineExceeded) {
		t.Fatalf("default timeout = %#v", result)
	}
	if result.Err.Error() != "context deadline exceeded: signal: killed" || result.Stderr != "partial diagnostic\n" {
		t.Fatalf("default timeout details = %#v", result)
	}
}

func TestRunInjectedTimeout(t *testing.T) {
	for _, parentCancel := range []bool{false, true} {
		t.Run(map[bool]string{false: "timeout", true: "parent_cancel"}[parentCancel], func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ready := &signalOnNewline{ch: make(chan struct{})}
			fired := make(chan struct{})
			go func() {
				select {
				case <-ready.ch:
					if parentCancel {
						cancel()
					} else {
						close(fired)
					}
				case <-ctx.Done():
				}
			}()
			result := Run(ctx, Spec{
				Binary: requireUnixShell(t), Args: []string{"-c", "printf 'partial diagnostic\\n' >&2; exec sleep 30"},
				Timeout: 300 * time.Millisecond,
				TimeoutSource: func(d time.Duration) <-chan struct{} {
					if d != 300*time.Millisecond {
						t.Errorf("source duration = %s", d)
					}
					return fired
				},
				StderrTee: ready,
			})
			wantClass, wantErr := Timeout, context.DeadlineExceeded
			if parentCancel {
				wantClass, wantErr = Cancelled, context.Canceled
			}
			if result.Class != wantClass || !errors.Is(result.Err, wantErr) {
				t.Fatalf("result = %#v; want class %v wrapping %v", result, wantClass, wantErr)
			}
			if result.Stderr != "partial diagnostic\n" {
				t.Errorf("stderr = %q", result.Stderr)
			}
			if !parentCancel && result.Err.Error() != "context deadline exceeded: signal: killed" {
				t.Errorf("timeout error = %q", result.Err)
			}
		})
	}
}
