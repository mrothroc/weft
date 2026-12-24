package roster

import (
	"encoding/json"
	"errors"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// startSleeper launches a real, long-lived child process and returns its PID.
// The child is killed and reaped on test cleanup. It is a genuine OS process so
// the roster's identity-verified liveness runs end to end (real Signal(0) + real
// procidentity.Probe), not a stub.
func startSleeper(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "120")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleeper: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	return cmd.Process.Pid
}

// probeOrSkip probes a live PID's identity, skipping on platforms where the
// probe is unsupported (the identity-verified path only exists on darwin/linux —
// the platforms weft actually ships workers on).
func probeOrSkip(t *testing.T, pid int) procidentity.Identity {
	t.Helper()
	id, err := procidentity.Probe(pid)
	if err == procidentity.ErrUnsupported {
		t.Skipf("procidentity unsupported on %s; roster liveness is verified on darwin/linux", runtime.GOOS)
	}
	if err != nil {
		t.Fatalf("probe pid %d: %v", pid, err)
	}
	return id
}

// TestBuild_RejectsPIDReuse proves liveness is IDENTITY-verified, not a bare
// Signal(0): an entry whose PID is alive but whose recorded start time does not
// match the running process (the PID-reuse scenario) is reported dead.
func TestBuild_RejectsPIDReuse(t *testing.T) {
	pid := startSleeper(t)
	id := probeOrSkip(t, pid)

	// Same live PID, but a start time far outside the tolerance window — as if
	// this PID had been recycled and now belongs to a different process.
	imposter := runtimeregistry.Entry{
		WorkerID:    "worker-imposter",
		PID:         pid,
		StartedAt:   id.StartedAt.Add(-time.Hour),
		Exe:         id.Exe,
		Mode:        runtimeregistry.ModeHeadless,
		ProjectRoot: t.TempDir(),
	}
	rows := Build([]runtimeregistry.Entry{imposter})
	if len(rows) != 1 {
		t.Fatalf("want 1 row, got %d", len(rows))
	}
	if rows[0].State != StateDead {
		t.Fatalf("PID-reuse entry reported %q; identity verification failed to reject it", rows[0].State)
	}
	assertLocalEvidence(t, rows[0], "verified_local")
}

// TestBuild_UnsupportedProbeIsUnknown verifies that when the platform cannot
// probe identity, a live PID renders "unknown" — never a false "alive".
func TestBuild_UnsupportedProbeIsUnknown(t *testing.T) {
	origAlive := isProcessAliveFn
	origProbe := probeFn
	t.Cleanup(func() { isProcessAliveFn = origAlive; probeFn = origProbe })

	isProcessAliveFn = func(int) bool { return true }
	probeFn = func(int) (procidentity.Identity, error) { return procidentity.Identity{}, procidentity.ErrUnsupported }

	rows := Build([]runtimeregistry.Entry{{
		WorkerID: "worker-x", PID: 4242, Mode: runtimeregistry.ModeForeground,
	}})
	rows = Merge(rows, []Row{FleetRow("worker-x", nil, "reachable", "")})
	if len(rows) != 1 || rows[0].State != StateUnknown {
		t.Fatalf("unsupported probe with fleet duplicate => %+v, want one unknown row", rows)
	}
	assertLocalEvidence(t, rows[0], "local_unverified")
}

// TestBuild_StateClassification pins the display contract for every probe
// outcome: only proven absence (Signal(0) false, ErrProcessGone, or a live
// identity mismatch) renders dead. Every uncertain probe error renders unknown
// with local_unverified evidence, never dead.
func TestBuild_StateClassification(t *testing.T) {
	origAlive := isProcessAliveFn
	origProbe := probeFn
	t.Cleanup(func() { isProcessAliveFn = origAlive; probeFn = origProbe })

	base := time.Date(2026, 7, 2, 14, 0, 0, 0, time.UTC)
	live := procidentity.Identity{StartedAt: base, Exe: "/bin/weft"}
	readErr := &procidentity.ReadError{PID: 42, Op: "test read", Err: errors.New("permission denied")}
	cases := []struct {
		name         string
		alive        bool
		live         procidentity.Identity
		probeErr     error
		wantState    string
		wantEvidence EvidenceLevel
	}{
		{
			name: "signal-zero false is proven absent", alive: false,
			wantState: StateDead, wantEvidence: EvidenceVerifiedLocal,
		},
		{
			name: "matching identity is alive", alive: true, live: live,
			wantState: StateAlive, wantEvidence: EvidenceVerifiedLocal,
		},
		{
			name: "mismatched live identity is dead", alive: true,
			live:      procidentity.Identity{StartedAt: base.Add(time.Hour), Exe: "/bin/weft"},
			wantState: StateDead, wantEvidence: EvidenceVerifiedLocal,
		},
		{
			name: "gone is dead", alive: true,
			probeErr:  &procidentity.ReadError{PID: 42, Op: "probe", Err: procidentity.ErrProcessGone},
			wantState: StateDead, wantEvidence: EvidenceVerifiedLocal,
		},
		{
			name: "args unavailable is unknown", alive: true,
			probeErr:  &procidentity.ProcessStateError{PID: 42, Kind: procidentity.ErrProcessArgsUnavailable},
			wantState: StateUnknown, wantEvidence: EvidenceLocalUnverified,
		},
		{
			name: "not exec is unknown", alive: true,
			probeErr:  &procidentity.ProcessStateError{PID: 42, Kind: procidentity.ErrProcessNotExec},
			wantState: StateUnknown, wantEvidence: EvidenceLocalUnverified,
		},
		{
			name: "exiting is unknown", alive: true,
			probeErr:  &procidentity.ProcessStateError{PID: 42, Kind: procidentity.ErrProcessExiting},
			wantState: StateUnknown, wantEvidence: EvidenceLocalUnverified,
		},
		{
			name: "exited unreaped is unknown", alive: true,
			probeErr:  &procidentity.ProcessStateError{PID: 42, Kind: procidentity.ErrProcessExited},
			wantState: StateUnknown, wantEvidence: EvidenceLocalUnverified,
		},
		{
			name: "unverifiable is unknown", alive: true,
			probeErr:  procidentity.ErrProcessUnverifiable,
			wantState: StateUnknown, wantEvidence: EvidenceLocalUnverified,
		},
		{
			name: "read error is unknown", alive: true,
			probeErr:  readErr,
			wantState: StateUnknown, wantEvidence: EvidenceLocalUnverified,
		},
		{
			name: "unsupported probe is unknown", alive: true,
			probeErr:  procidentity.ErrUnsupported,
			wantState: StateUnknown, wantEvidence: EvidenceLocalUnverified,
		},
		{
			name: "unclassified error is unknown", alive: true,
			probeErr:  errors.New("unexpected probe failure"),
			wantState: StateUnknown, wantEvidence: EvidenceLocalUnverified,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isProcessAliveFn = func(int) bool { return tc.alive }
			probeFn = func(int) (procidentity.Identity, error) { return tc.live, tc.probeErr }

			rows := Build([]runtimeregistry.Entry{{
				WorkerID: "worker-x", PID: 42, StartedAt: base, Exe: "/bin/weft",
				Mode: runtimeregistry.ModeForeground,
			}})
			if len(rows) != 1 {
				t.Fatalf("want 1 row, got %d", len(rows))
			}
			if rows[0].State != tc.wantState {
				t.Errorf("state = %q, want %q", rows[0].State, tc.wantState)
			}
			if rows[0].EvidenceLevel != tc.wantEvidence {
				t.Errorf("evidence = %q, want %q", rows[0].EvidenceLevel, tc.wantEvidence)
			}
		})
	}
}

// TestBuild_SortsAndLabels verifies rows are sorted by worker id and every row
// reports the local location with a rendered mode/state/shape.
func TestBuild_SortsAndLabels(t *testing.T) {
	origAlive := isProcessAliveFn
	origProbe := probeFn
	t.Cleanup(func() { isProcessAliveFn = origAlive; probeFn = origProbe })
	// Report dead deterministically so this test needs no live process.
	isProcessAliveFn = func(int) bool { return false }

	rows := Build([]runtimeregistry.Entry{
		{WorkerID: "worker-b", PID: 2, Mode: runtimeregistry.ModeHeadless},
		{WorkerID: "worker-a", PID: 1, Mode: runtimeregistry.ModeForeground},
	})
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %d", len(rows))
	}
	if rows[0].WorkerID != "worker-a" || rows[1].WorkerID != "worker-b" {
		t.Fatalf("rows not sorted by worker id: %+v", rows)
	}
	for _, r := range rows {
		if r.Location != LocationLocal {
			t.Fatalf("row %q location = %q, want %q", r.WorkerID, r.Location, LocationLocal)
		}
		if r.State != StateDead {
			t.Fatalf("row %q state = %q, want %q", r.WorkerID, r.State, StateDead)
		}
		if r.Mode == "" || r.Shape == "" {
			t.Fatalf("row %q missing mode/shape: %+v", r.WorkerID, r)
		}
	}
}

func assertLocalEvidence(t *testing.T, row Row, want string) {
	t.Helper()
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var output map[string]string
	if err := json.Unmarshal(raw, &output); err != nil {
		t.Fatal(err)
	}
	if output["evidence_level"] != want {
		t.Fatalf("local row %s, want evidence_level=%s", raw, want)
	}
}
