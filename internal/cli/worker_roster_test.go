package cli

import (
	"bytes"
	"context"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/roster"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
	"wefthq.dev/weft/internal/workerlabels"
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
// probe is unsupported (the AC exercises the identity-verified path, which only
// exists on darwin/linux — the platforms weft actually ships workers on).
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

// TestWorkerListRoster_IdentityVerifiedLiveness is the CLI-side acceptance test:
// with 3 workers recorded (2 live, 1 killed), `weft worker list` renders 3
// distinct rows with the right id/mode/state, the killed worker is not alive,
// and the rendered output carries no synthetic `local:<executor>` rows. The
// roster CORE now lives in internal/worker/roster; this test proves the CLI
// adapter (roster.Build + renderRoster) still produces the honest table.
//
// Run: cd ../weft && go test ./internal/cli/ -run TestWorkerListRoster -count=1
func TestWorkerListRoster_IdentityVerifiedLiveness(t *testing.T) {
	reg, err := runtimeregistry.NewAt(t.TempDir())
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	// Two genuinely-live workers with real, probed identities.
	pidA := startSleeper(t)
	idA := probeOrSkip(t, pidA)
	pidB := startSleeper(t)
	idB := probeOrSkip(t, pidB)

	// A third worker that is started, then killed and reaped, so its PID is
	// dead by the time the roster runs.
	dead := exec.Command("sleep", "120")
	if err := dead.Start(); err != nil {
		t.Fatalf("start dead sleeper: %v", err)
	}
	pidC := dead.Process.Pid
	idC := probeOrSkip(t, pidC)
	if err := dead.Process.Kill(); err != nil {
		t.Fatalf("kill dead sleeper: %v", err)
	}
	if _, err := dead.Process.Wait(); err != nil {
		t.Logf("wait dead sleeper: %v", err) // reaped; state may report the signal
	}

	entries := []runtimeregistry.Entry{
		{WorkerID: "worker-alpha", PID: pidA, StartedAt: idA.StartedAt, Exe: idA.Exe, ProjectRoot: t.TempDir(), Mode: runtimeregistry.ModeForeground},
		{WorkerID: "worker-bravo", PID: pidB, StartedAt: idB.StartedAt, Exe: idB.Exe, ProjectRoot: t.TempDir(), Mode: runtimeregistry.ModeHeadless},
		{WorkerID: "worker-charlie", PID: pidC, StartedAt: idC.StartedAt, Exe: idC.Exe, ProjectRoot: t.TempDir(), Mode: runtimeregistry.ModeHeadless},
	}
	for _, e := range entries {
		if err := reg.Write(e); err != nil {
			t.Fatalf("write entry %s: %v", e.WorkerID, err)
		}
	}

	listed, err := reg.List()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	rows := roster.Build(listed)

	// Three distinct rows.
	if len(rows) != 3 {
		t.Fatalf("roster has %d rows, want 3: %+v", len(rows), rows)
	}
	seen := map[string]roster.Row{}
	for _, r := range rows {
		if _, dup := seen[r.WorkerID]; dup {
			t.Fatalf("duplicate row for %s", r.WorkerID)
		}
		seen[r.WorkerID] = r
	}

	// State + mode per worker.
	if got := seen["worker-alpha"]; got.State != roster.StateAlive || got.Mode != string(runtimeregistry.ModeForeground) {
		t.Fatalf("worker-alpha = %+v, want alive/foreground", got)
	}
	if got := seen["worker-bravo"]; got.State != roster.StateAlive || got.Mode != string(runtimeregistry.ModeHeadless) {
		t.Fatalf("worker-bravo = %+v, want alive/headless", got)
	}
	// The killed worker must NOT be alive.
	if got := seen["worker-charlie"]; got.State == roster.StateAlive {
		t.Fatalf("worker-charlie is %q, want not alive (killed)", got.State)
	}

	// Rendered output: 3 rows, no synthetic executor rows.
	var buf bytes.Buffer
	if err := renderRoster(&buf, rows); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := buf.String()
	if strings.Contains(out, "local:") {
		t.Fatalf("roster output must not contain synthetic local:<executor> rows:\n%s", out)
	}
	for _, want := range []string{"WORKER", "LOCATION", "MODE", "STATE", "SHAPE", "worker-alpha", "worker-bravo", "worker-charlie"} {
		if !strings.Contains(out, want) {
			t.Fatalf("roster output missing %q:\n%s", want, out)
		}
	}
}

// rosterLocation extracts the LOCATION cell (2nd column) for the row whose first
// column is workerID, from renderRoster's aligned table output. Cells never
// contain spaces (ids/locations/modes/states are single tokens; shapes use
// underscores), so a field split is unambiguous.
func rosterLocation(t *testing.T, table, workerID string) string {
	t.Helper()
	for _, line := range strings.Split(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == workerID {
			return fields[1]
		}
	}
	t.Fatalf("no row for %q in:\n%s", workerID, table)
	return ""
}

// TestRunWorkerListRoster_FleetMergeGated is the CLI-side acceptance test for the
// fleet merge: with the daemon:worker-fleet gate ON, `weft worker list` merges a
// (fake) remote fleet with the local runtime-registry roster and renders DISTINCT
// LOCATIONs sourced from labels (a genuinely-live local self-hosted worker ->
// local; a remote worker -> cloud). With the gate OFF (OSS mode) the fleet source
// is never consulted and the roster stays local-only — proving F1/F2 plumbing is
// live only in cloud mode and the OSS path is unchanged.
//
// A fake fleet source is acceptance evidence: a live remote fleet needs cloud creds.
//
// Run: cd ../weft && go test ./internal/cli/ -run TestRunWorkerListRoster_FleetMergeGated -count=1
func TestRunWorkerListRoster_FleetMergeGated(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	// Hermetic HOME so runtimeregistry.New() (default ~/.weft/runtime/workers)
	// resolves to a temp dir instead of the developer's real home.
	t.Setenv("HOME", t.TempDir())

	// Seed one genuinely-live local worker so roster.Build produces a real,
	// identity-verified local row (LOCATION=local) — not a stub.
	pid := startSleeper(t)
	id := probeOrSkip(t, pid)
	reg, err := runtimeregistry.NewWithInputs(runtimepath.Capture())
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	if err := reg.Write(runtimeregistry.Entry{
		WorkerID:    "local-worker-1",
		PID:         pid,
		StartedAt:   id.StartedAt,
		Exe:         id.Exe,
		ProjectRoot: t.TempDir(),
		Mode:        runtimeregistry.ModeForeground,
	}); err != nil {
		t.Fatalf("write local entry: %v", err)
	}

	origGate, origProvider, origDrain := workerFleetAdvertised, fleetRosterProvider, processDrainListingAdvertised
	t.Cleanup(func() {
		workerFleetAdvertised, fleetRosterProvider, processDrainListingAdvertised = origGate, origProvider, origDrain
	})
	// Drain listing is a separate capability. This fixture only owns the fleet.
	processDrainListingAdvertised = func() bool { return false }

	// Fake remote fleet: one platform-managed remote worker, built purely from labels.
	var providerCalls int
	fleetRosterProvider = func(ctx context.Context) ([]roster.Row, error) {
		providerCalls++
		return []roster.Row{
			roster.FleetRow("cloud-job-9", map[string]string{
				workerlabels.LabelClass: workerlabels.ClassCloud,
				workerlabels.LabelShape: workerlabels.ShapeEphemeralSandbox,
			}, "active", workerlabels.Hostname()),
		}, nil
	}

	newCmd := func(out *bytes.Buffer) *cobra.Command {
		cmd := &cobra.Command{}
		cmd.SetOut(out)
		cmd.SetErr(out)
		return cmd
	}

	// Gate ON (cloud mode): local + cloud merged, distinct LOCATION from labels.
	workerFleetAdvertised = func() bool { return true }
	var on bytes.Buffer
	bindProcessProject(t)
	if err := runWorkerListRoster(newCmd(&on), false, testRuntimeInputs()); err != nil {
		t.Fatalf("gate-on list: %v", err)
	}
	if providerCalls != 1 {
		t.Fatalf("fleet provider called %d times with gate on, want 1", providerCalls)
	}
	localLoc := rosterLocation(t, on.String(), "local-worker-1")
	cloudLoc := rosterLocation(t, on.String(), "cloud-job-9")
	if localLoc != roster.LocationLocal {
		t.Errorf("local worker LOCATION = %q, want %q", localLoc, roster.LocationLocal)
	}
	if cloudLoc != roster.LocationCloud {
		t.Errorf("cloud worker LOCATION = %q, want %q", cloudLoc, roster.LocationCloud)
	}
	if localLoc == cloudLoc {
		t.Fatalf("local and cloud workers must render DISTINCT LOCATIONs; both = %q", localLoc)
	}

	// Gate OFF (OSS mode): fleet never consulted, roster local-only, unchanged.
	providerCalls = 0
	workerFleetAdvertised = func() bool { return false }
	var off bytes.Buffer
	bindProcessProject(t)
	if err := runWorkerListRoster(newCmd(&off), false, testRuntimeInputs()); err != nil {
		t.Fatalf("gate-off list: %v", err)
	}
	if providerCalls != 0 {
		t.Fatalf("OSS mode must not consult the fleet source; called %d times", providerCalls)
	}
	if strings.Contains(off.String(), "cloud-job-9") {
		t.Fatalf("OSS mode leaked a fleet row:\n%s", off.String())
	}
	if got := rosterLocation(t, off.String(), "local-worker-1"); got != roster.LocationLocal {
		t.Errorf("OSS local worker LOCATION = %q, want %q", got, roster.LocationLocal)
	}
}

func TestWorkerRosterRendersSanitizedLeaseLoss(t *testing.T) {
	var out bytes.Buffer
	err := renderRoster(&out, roster.Build([]runtimeregistry.Entry{{WorkerID: "worker", LastLeaseLoss: &runtimeregistry.LeaseLossRecord{TaskID: "task", ExecutionID: "run", LeaseID: "fingerprint", Reason: "owner_mismatch\nspoof", CleanupState: "confirmed"}}}))
	if err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"LAST LEASE LOSS", "task=task", "execution=run", "lease=fingerprint", "cleanup=confirmed", "owner_mismatch�spoof"} {
		if !strings.Contains(text, want) {
			t.Fatalf("public CLI loss missing %q: %s", want, text)
		}
	}
}
