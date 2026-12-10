//go:build unix

package executor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/testutil/gitfixture"
)

func TestFleetGitStalledTransfers(t *testing.T) {
	for _, phase := range []string{"fetch", "push"} {
		t.Run(phase, func(t *testing.T) {
			f := newFleetGitFixture(t)
			managedCommit(t, f.checkout, "result")
			head := gitfixture.Run(t, f.checkout, "rev-parse", "HEAD")
			// An override of three attempts distinguishes the configured bound from the default.
			f.config.Transfer.TransferTimeout = 250 * time.Millisecond
			f.config.Transfer.Attempts = 3
			f.config.Transfer.OperationTimeout = 5 * time.Second
			log := installFleetGitStall(t, phase)
			adapter := f.adapter(t)
			ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
			defer cancel()
			start := time.Now()

			var err error
			if phase == "fetch" {
				_, err = adapter.FetchBase(ctx, f.binding, f.descriptor)
			} else {
				err = adapter.PushResult(ctx, f.binding, f.descriptor, f.checkout, FleetGitPush{Ref: f.descriptor.ResultRef, HeadOID: head})
			}
			elapsed := time.Since(start)
			requireFleetGitError(t, err, FleetGitTransferTimeout, phase)
			assertFleetGitJoined(t, log, f.config.Transfer.Attempts)
			if elapsed < 3*f.config.Transfer.TransferTimeout || elapsed > f.config.Transfer.OperationTimeout {
				t.Fatalf("%s stalled for %s outside configured transfer budgets", phase, elapsed)
			}
			if phase == "push" {
				if refs := gitfixture.Run(t, f.results, "for-each-ref", "--format=%(refname)"); refs != "" {
					t.Fatalf("stalled push created unexpected refs %q", refs)
				}
			}
		})
	}
}

func TestFleetGitOperationCapIncludesBackoff(t *testing.T) {
	f := newFleetGitFixture(t)
	f.config.Transfer.TransferTimeout = 250 * time.Millisecond
	f.config.Transfer.Attempts = 4
	f.config.Transfer.RetryBackoff = 2 * time.Second
	f.config.Transfer.OperationTimeout = 650 * time.Millisecond
	log := installFleetGitStall(t, "fetch")
	adapter := f.adapter(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	start := time.Now()

	_, err := adapter.FetchBase(ctx, f.binding, f.descriptor)
	requireFleetGitError(t, err, FleetGitTransferTimeout, "fetch")
	assertFleetGitJoined(t, log, 1)
	if elapsed := time.Since(start); elapsed >= f.config.Transfer.RetryBackoff {
		t.Fatalf("operation waited through a %s backoff despite %s cap: %s", f.config.Transfer.RetryBackoff, f.config.Transfer.OperationTimeout, elapsed)
	}
}

func TestFleetGitLeaseCancellationWins(t *testing.T) {
	f := newFleetGitFixture(t)
	f.config.Transfer.TransferTimeout = 4 * time.Second
	log := installFleetGitStall(t, "fetch")
	adapter := f.adapter(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	lost := errors.New("fixture lease revoked")
	done := make(chan error, 1)
	go func() {
		_, err := adapter.FetchBase(ctx, f.binding, f.descriptor)
		done <- err
	}()

	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	watchdog := time.NewTimer(3 * time.Second)
	defer watchdog.Stop()
	for {
		if record, err := os.ReadFile(log); err == nil && strings.HasSuffix(string(record), "\n") {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("fetch returned before controlled child started: %v", err)
		case <-watchdog.C:
			t.Fatal("controlled fetch child did not start")
		case <-ticker.C:
		}
	}

	cancel(lost)
	select {
	case err := <-done:
		var typed *FleetGitError
		if !errors.Is(err, lost) || (errors.As(err, &typed) && typed.Code == FleetGitTransferTimeout) {
			t.Errorf("lease cancellation lost precedence: %T %v", err, err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled fetch failed to return")
	}
	assertFleetGitJoined(t, log, 1)
}

func installFleetGitStall(t *testing.T, phase string) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "real-git"), []byte(git+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "phase"), []byte(phase+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// The wrapper forwards real Git setup and verification. On the selected
	// subcommand it parks a child and waits, recording ownership for the test.
	const script = `#!/bin/sh
dir=${0%/*}
IFS= read -r real_git < "$dir/real-git"
IFS= read -r phase < "$dir/phase"
for arg do
    [ "$arg" = "$phase" ] || continue
    /bin/sleep 10 &
    child=$!
    trap 'kill "$child" 2>/dev/null; wait "$child" 2>/dev/null; exit 143' TERM
    printf '%s %s\n' "$$" "$child" >> "$dir/attempts"
    wait "$child"
    exit 1
done
exec "$real_git" "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return filepath.Join(dir, "attempts")
}

// fleetGitJoinWait bounds how long a stalled transfer may leave an
// already-signalled transport process observable after FetchBase or PushResult
// returns. The adapter group-SIGKILLs the wrapper and every process it forked,
// so the signal is delivered before the call returns; a loaded host can still
// lag the kernel scheduling that termination and reaping the orphaned child.
// The bound is deliberately far below the 10s stall child's lifetime, so a
// transport process that was never signalled still fails the join assertion.
const fleetGitJoinWait = 3 * time.Second

// fleetGitJoinPoll is the interval between liveness samples while a signalled
// transport process finishes dying.
const fleetGitJoinPoll = 5 * time.Millisecond

func assertFleetGitJoined(t *testing.T, log string, attempts int) {
	t.Helper()
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(rows) != attempts {
		t.Errorf("started %d transfers, want %d: %q", len(rows), attempts, raw)
	}
	for _, row := range rows {
		fields := strings.Fields(row)
		if len(fields) != 2 {
			t.Fatalf("invalid transport PID record %q", row)
		}
		for _, field := range fields {
			pid, err := strconv.Atoi(field)
			if err != nil || pid <= 1 {
				t.Fatalf("invalid transport PID %q", field)
			}
			assertFleetGitProcessGone(t, pid)
		}
	}
}

// assertFleetGitProcessGone polls until the recorded transport PID reports
// ESRCH. A single sample races the kernel's delivery of the group SIGKILL the
// adapter already sent: the orphaned child can remain observable as runnable
// (pending signal) or a zombie for a few milliseconds under load. The failure
// names the observed state so a genuinely running process is distinguishable
// from reaping latency.
func assertFleetGitProcessGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(fleetGitJoinWait)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("transfer returned before Git process %d disappeared: %v (state %s)", pid, err, fleetGitProcessState(pid))
			return
		}
		time.Sleep(fleetGitJoinPoll)
	}
}

// fleetGitProcessState reports whether a still-observable PID is a zombie, so
// reaping latency of an already-signalled child reads differently from a
// transport process that is still running.
func fleetGitProcessState(pid int) string {
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return "unavailable"
	}
	state := strings.TrimSpace(string(out))
	switch {
	case state == "":
		return "unavailable"
	case strings.HasPrefix(state, "Z"):
		return "zombie " + state
	default:
		return "running " + state
	}
}

// TestFleetGitJoinedPollsSignalledProcess proves the join assertion tolerates
// the gap between a delivered fatal signal and the kernel reaping the child.
// The child is a real process that has received SIGKILL but is not yet reaped:
// the exact state a loaded host exposes after the adapter's group signal. A
// one-shot liveness sample fails here; the bounded wait passes once it is
// reaped.
func TestFleetGitJoinedPollsSignalledProcess(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() {
		defer close(reaped)
		// Hold the zombie briefly to reproduce the post-return window, then reap
		// it the way the kernel reaps an orphaned group member.
		time.Sleep(200 * time.Millisecond)
		_ = cmd.Wait()
	}()

	log := filepath.Join(t.TempDir(), "attempts")
	row := strconv.Itoa(pid) + " " + strconv.Itoa(pid) + "\n"
	if err := os.WriteFile(log, []byte(row), 0600); err != nil {
		t.Fatal(err)
	}
	assertFleetGitJoined(t, log, 1)
	<-reaped
}
