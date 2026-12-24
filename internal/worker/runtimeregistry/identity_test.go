package runtimeregistry

import (
	"errors"
	"fmt"
	"os/exec"
	"testing"
	"time"

	"wefthq.dev/weft/internal/procidentity"
)

// TestClassify covers the pure verdict mapping over a procidentity probe result.
func TestClassify(t *testing.T) {
	base := time.Date(2026, 7, 2, 14, 0, 0, 0, time.UTC)
	entry := Entry{PID: 4242, StartedAt: base, Exe: "/bin/weft"}

	cases := []struct {
		name     string
		live     procidentity.Identity
		probeErr error
		want     Verdict
	}{
		{
			name: "exact match authorizes",
			live: procidentity.Identity{StartedAt: base, Exe: "/bin/weft"},
			want: VerdictMatch,
		},
		{
			name: "different start time is a definitive mismatch",
			live: procidentity.Identity{StartedAt: base.Add(time.Hour), Exe: "/bin/weft"},
			want: VerdictMismatch,
		},
		{
			name: "different exe is a mismatch",
			live: procidentity.Identity{StartedAt: base, Exe: "/usr/bin/other"},
			want: VerdictMismatch,
		},
		{
			name:     "unsupported-platform probe error fails closed to uncertain",
			probeErr: procidentity.ErrUnsupported,
			want:     VerdictUncertain,
		},
		{
			name:     "generic probe error (not the sentinel) is uncertain, never a definitive gone",
			probeErr: errors.New("read stat: permission denied"),
			want:     VerdictUncertain,
		},
		{
			name:     "args unavailable is uncertain: no signal and no prune",
			probeErr: &procidentity.ProcessStateError{PID: 4242, Kind: procidentity.ErrProcessArgsUnavailable},
			want:     VerdictUncertain,
		},
		{
			name:     "not exec is uncertain: no signal and no prune",
			probeErr: &procidentity.ProcessStateError{PID: 4242, Kind: procidentity.ErrProcessNotExec},
			want:     VerdictUncertain,
		},
		{
			name:     "exiting is uncertain: no signal and no prune",
			probeErr: &procidentity.ProcessStateError{PID: 4242, Kind: procidentity.ErrProcessExiting},
			want:     VerdictUncertain,
		},
		{
			name:     "exited unreaped is uncertain: no signal and no prune",
			probeErr: &procidentity.ProcessStateError{PID: 4242, Kind: procidentity.ErrProcessExited},
			want:     VerdictUncertain,
		},
		{
			name:     "unverifiable is uncertain: no signal and no prune",
			probeErr: procidentity.ErrProcessUnverifiable,
			want:     VerdictUncertain,
		},
		{
			name:     "read error is uncertain: no signal and no prune",
			probeErr: &procidentity.ReadError{PID: 4242, Op: "probe", Err: errors.New("permission denied")},
			want:     VerdictUncertain,
		},
		{
			name:     "definitive ErrProcessGone sentinel authorizes pruning",
			probeErr: fmt.Errorf("procidentity: pid 4242: %w", procidentity.ErrProcessGone),
			want:     VerdictGone,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := entry.classify(tc.live, tc.probeErr); got != tc.want {
				t.Fatalf("classify = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestVerifyLiveAgainstRealProcess exercises the delegation to procidentity end to
// end: a matching entry stamped from the SAME probe verifies as Match, a bogus
// entry as Mismatch, and a dead pid as Uncertain (fail closed).
func TestVerifyLiveAgainstRealProcess(t *testing.T) {
	c := exec.Command("sleep", "60")
	if err := c.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	t.Cleanup(func() { _ = c.Process.Kill(); _, _ = c.Process.Wait() })
	pid := c.Process.Pid

	live, err := procidentity.Probe(pid)
	if err != nil {
		t.Fatalf("procidentity.Probe(%d): %v", pid, err)
	}
	match := Entry{PID: pid, StartedAt: live.StartedAt, Exe: live.Exe}
	if v := match.VerifyLive(); v != VerdictMatch {
		t.Fatalf("matching entry VerifyLive = %v, want Match", v)
	}

	bogus := Entry{PID: pid, StartedAt: time.Now().Add(-time.Hour), Exe: "/nonexistent/old"}
	if v := bogus.VerifyLive(); v != VerdictMismatch {
		t.Fatalf("bogus (pid-reuse) entry VerifyLive = %v, want Mismatch", v)
	}

	// Kill and reap, then a probe of the now-definitively-gone pid must classify as
	// VerdictGone (the process is provably absent, kill(pid,0)==ESRCH) so the stop
	// path can prune the stale entry — NOT the old fail-closed Uncertain.
	_ = c.Process.Kill()
	_, _ = c.Process.Wait()
	time.Sleep(50 * time.Millisecond)
	dead := Entry{PID: pid, StartedAt: live.StartedAt, Exe: live.Exe}
	if v := dead.VerifyLive(); v != VerdictGone {
		t.Fatalf("dead pid VerifyLive = %v, want Gone", v)
	}
}
