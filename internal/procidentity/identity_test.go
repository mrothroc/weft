package procidentity

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"
)

// TestProbeSelf probes the current process and asserts the identity is
// plausible: a non-zero start time in the past and a non-empty exe path. Skips
// on platforms without an implementation.
func TestProbeSelf(t *testing.T) {
	id, err := Probe(os.Getpid())
	if err == ErrUnsupported {
		t.Skipf("procidentity unsupported on %s", runtime.GOOS)
	}
	if err != nil {
		t.Fatalf("probe self: %v", err)
	}
	if id.StartedAt.IsZero() || id.StartedAt.After(time.Now().Add(time.Minute)) {
		t.Fatalf("implausible start time %v", id.StartedAt)
	}
	if id.Exe == "" {
		t.Fatalf("empty exe for self")
	}
	// A second probe of the same process must match the first: identity is
	// stable, and this is exactly the record-then-verify round trip the roster
	// relies on.
	again, err := Probe(os.Getpid())
	if err != nil {
		t.Fatalf("re-probe self: %v", err)
	}
	if !id.Matches(again) {
		t.Fatalf("self identity did not match across two probes: %v vs %v", id, again)
	}
}

// TestProbe_ProcessGone proves the gone-vs-unreadable distinction: probing a PID
// whose process has definitively exited must surface ErrProcessGone (so a caller
// like `weft worker stop` can prune the stale entry), while probing a live
// process (self) must NOT. This is the sentinel the fail-closed prune path keys
// on.
func TestProbe_ProcessGone(t *testing.T) {
	if _, err := Probe(os.Getpid()); errors.Is(err, ErrUnsupported) {
		t.Skipf("procidentity unsupported on %s", runtime.GOOS)
	}
	// Spawn a trivial child, capture its PID, then wait for it to fully exit and
	// be reaped. Its PID is now free — a definitive "gone".
	c := exec.Command("sleep", "0")
	if err := c.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	pid := c.Process.Pid
	_ = c.Wait() // reap; process is now gone

	if _, err := Probe(pid); !errors.Is(err, ErrProcessGone) {
		t.Fatalf("probe of gone pid %d: got %v, want ErrProcessGone", pid, err)
	}
	// A live process must never be reported as gone.
	if _, err := Probe(os.Getpid()); errors.Is(err, ErrProcessGone) {
		t.Fatalf("probe of self (live) wrongly reported ErrProcessGone")
	}
}

func TestMatches(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	want := Identity{StartedAt: base, Exe: "/usr/bin/weft"}

	cases := []struct {
		name string
		live Identity
		want bool
	}{
		{"exact", Identity{StartedAt: base, Exe: "/usr/bin/weft"}, true},
		{"within tolerance", Identity{StartedAt: base.Add(startTimeTolerance - time.Millisecond), Exe: "/usr/bin/weft"}, true},
		{"negative within tolerance", Identity{StartedAt: base.Add(-(startTimeTolerance - time.Millisecond)), Exe: "/usr/bin/weft"}, true},
		{"outside tolerance", Identity{StartedAt: base.Add(startTimeTolerance + time.Second), Exe: "/usr/bin/weft"}, false},
		{"exe mismatch", Identity{StartedAt: base, Exe: "/usr/bin/other"}, false},
		// Regression: a centuries-apart pair must NOT match. time.Sub would
		// saturate to math.MinInt64 and its negation overflow back negative,
		// spuriously satisfying a naive tolerance check.
		{"far future does not match", Identity{StartedAt: base.AddDate(5000, 0, 0), Exe: "/usr/bin/weft"}, false},
		{"far past does not match", Identity{StartedAt: base.AddDate(-5000, 0, 0), Exe: "/usr/bin/weft"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := want.Matches(tc.live); got != tc.want {
				t.Fatalf("Matches(%+v) = %v, want %v", tc.live, got, tc.want)
			}
		})
	}
}

// TestMatches_ZeroStartTimeNeverMatches is the security regression for the
// time.Sub overflow: a zero (unset/malformed) StartedAt must never be treated
// as a live process, or a garbage registry entry could spoof "alive" for any
// running PID and defeat identity-verified liveness.
func TestMatches_ZeroStartTimeNeverMatches(t *testing.T) {
	live := Identity{StartedAt: time.Now(), Exe: "/usr/bin/weft"}
	if (Identity{Exe: "/usr/bin/weft"}).Matches(live) {
		t.Fatalf("zero want.StartedAt must not match a live process")
	}
	want := Identity{StartedAt: time.Now(), Exe: "/usr/bin/weft"}
	if want.Matches(Identity{Exe: "/usr/bin/weft"}) {
		t.Fatalf("zero live.StartedAt must not match")
	}
}

// TestMatches_EmptyExeSkipsExeCheck documents that an empty recorded exe falls
// back to start-time-only verification (best-effort when the platform could not
// resolve the exe).
func TestMatches_EmptyExeSkipsExeCheck(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	want := Identity{StartedAt: base} // no Exe
	if !want.Matches(Identity{StartedAt: base, Exe: "/anything"}) {
		t.Fatalf("empty want.Exe should skip exe check and match on start time")
	}
	if want.Matches(Identity{StartedAt: base.Add(time.Hour), Exe: "/anything"}) {
		t.Fatalf("empty want.Exe must still enforce start-time match")
	}
}
