//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/workerlabels"
)

// These roster evidence tests launch a real detached worker through the unix
// startup fixture in worker_startup_test.go, so they share its build constraint.

func TestWorkerListRosterKilledReadyWorker(t *testing.T) {
	path := admissionProject(t, "claude", true)
	reg := rosterEvidenceRegistry(t)
	launch, workerID, stdout, err := runRosterDetached(t, path, "roster-ready")
	if err != nil || launch == nil || stdout != workerID+"\n" {
		t.Fatalf("ready child did not complete PREPARED/COMMIT: stdout=%q, id=%q, err=%v", stdout, workerID, err)
	}
	waitForRosterCommit(t, launch)
	entry, err := reg.Read(workerID)
	if err != nil || entry.PID != launch.pid {
		t.Fatalf("ready child did not publish its own process: %+v, %v", entry, err)
	}
	probeOrSkip(t, entry.PID)
	tr := withDrainListingRouter(t, true, false)
	echo := rosterFleetItem(entry.WorkerID, workerlabels.Hostname()+"-other", "online")
	setEcho := func() {
		tr.responses[host.MethodWorkerList] = rosterListResponse(t, host.WorkerListResult{Workers: []host.WorkerListItem{echo}})
	}
	setEcho()
	want := map[string]rosterVerdict{entry.WorkerID: {"local", "alive", "verified_local"}}
	assertRosterTable(t, runRosterEvidence(t), want)
	assertRosterJSON(t, runRosterEvidence(t, "--json"), want)
	if err := launch.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := launch.cmd.Wait(); err == nil || launch.cmd.ProcessState == nil {
		t.Fatalf("killed child was not reaped: %v", err)
	}
	// An abrupt exit leaves the registry entry intact. Both legacy and canonical
	// fleet reports must lose to the local verdict even after the process dies.
	want[entry.WorkerID] = rosterVerdict{"local", "dead", "verified_local"}
	now := time.Now().UTC()
	orphan := host.WorkerListItem{WorkerID: "orphan-hold", Status: "reachable", ProcessDrainMode: "hold_v1"}
	hold := public.WorkerProcessDrainStatus{
		Provider: "provider", TaskID: "task", ExecutionCorrelation: "unavailable",
		HoldID: "hold", HoldRevision: 2, LeaseID: strings.Repeat("b", 64),
		State: "held_unknown", ObservedAt: now, HeldAt: &now,
		Drain: &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}},
	}
	orphan.ProcessDrains = []public.WorkerProcessDrainStatus{hold}
	ready := host.WorkerListItem{WorkerID: entry.WorkerID, Status: "reachable", ProcessDrainMode: "hold_v1", ProcessDrains: []public.WorkerProcessDrainStatus{hold}}
	marker := public.WorkerProcessDrainStatus{
		Provider: "provider", TaskID: "task", ExecutionID: "prior", LeaseID: strings.Repeat("c", 64),
		State: "legacy_unproven_settle", ObservedAt: now,
		Drain: &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}},
	}
	entry.LastProcessDrain = &marker
	if err := reg.Write(entry); err != nil {
		t.Fatalf("retain local process-drain marker: %v", err)
	}
	processDrainListingAdvertised = func() bool { return true }
	tr.optedResponse = rosterListResponse(t, host.WorkerListResult{ObservedAt: &now, Workers: []host.WorkerListItem{ready, orphan}})
	for _, status := range []string{"online", "reachable"} {
		echo.Status = status
		setEcho()
		table := runRosterEvidence(t)
		assertRosterTable(t, table, want)
		if !strings.Contains(table, "hold_id=hold hold_revision=2") {
			t.Fatalf("hold evidence missing from table: %s", table)
		}
		raw := runRosterEvidence(t, "--output-format=json")
		result := assertRosterJSON(t, raw, map[string]rosterVerdict{
			entry.WorkerID: want[entry.WorkerID], "orphan-hold": {},
		})
		var fields struct {
			Workers []map[string]json.RawMessage `json:"workers"`
		}
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"status", "location", "evidence_level"} {
			if _, present := fields.Workers[1][key]; present {
				t.Fatalf("detail-only item carries %s: %s", key, raw)
			}
		}
		if result.ObservedAt == nil || !result.ObservedAt.Equal(now) {
			t.Fatalf("observation timestamp lost: %s", raw)
		}
		for _, item := range result.Workers {
			if item.Mode != "hold_v1" || len(item.Drains) == 0 || item.Drains[0].HoldRevision != 2 || item.Drains[0].State != "held_unknown" {
				t.Fatalf("hold diagnostics lost: %s", raw)
			}
		}
		if got := result.Workers[0].Drains; len(got) != 2 || got[1].State != "legacy_unproven_settle" {
			t.Fatalf("local legacy marker lost: %s", raw)
		}
	}
}

func runRosterDetached(t *testing.T, path, role string) (*headlessWorkerLaunch, string, string, error) {
	t.Helper()
	old := spawnHeadlessWorker
	defer func() { spawnHeadlessWorker = old }()
	var launch *headlessWorkerLaunch
	var attempted string
	spawnHeadlessWorker = func(_ string, args []string, _ string, _ time.Time, inputs runtimepath.ProcessInputs) (*headlessWorkerLaunch, error) {
		attempted = flagArgValue(args, "--"+flagHeadlessWorkerID)
		inputs.Paths = fixtureEnvironment(fixtureInputs{inputs.Paths}, "WEFT_TEST_ROSTER_ID", attempted).Inputs
		launch = startupFixture(t, role, inputs)
		// Keep the real process handle so the test can kill and reap this child.
		launch.releaseFn = func() error { return nil }
		t.Cleanup(func() {
			if launch.cmd.ProcessState == nil {
				_ = launch.cmd.Process.Kill()
				_ = launch.cmd.Wait()
			}
		})
		return launch, nil
	}
	cmd := admissionWorkerCmd(path, true)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{})
	err := cmd.ExecuteContext(t.Context())
	return launch, attempted, out.String(), err
}

func waitForRosterCommit(t *testing.T, launch *headlessWorkerLaunch) {
	t.Helper()
	// The marker acknowledges that the child consumed COMMIT before we kill it.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(startupMarker(launch)); err == nil {
			return
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("child did not acknowledge COMMIT")
}

func TestWorkerListRosterExitsBeforeReady(t *testing.T) {
	path := admissionProject(t, "claude", true)
	reg := rosterEvidenceRegistry(t)
	_, attempted, stdout, err := runRosterDetached(t, path, "roster-exit")
	if attempted == "" || err == nil || !strings.Contains(err.Error(), "did not become ready") || stdout != "" {
		t.Fatalf("expected detached refusal after spawning: id=%q, stdout=%q, err=%v", attempted, stdout, err)
	}
	assertRosterRegistryEmpty(t, reg)
	echo := rosterFleetItem(attempted, workerlabels.Hostname(), "reachable")
	tr := withFakeDaemonRouter(t, map[string]json.RawMessage{host.MethodWorkerList: rosterListResponse(t, host.WorkerListResult{Workers: []host.WorkerListItem{echo}})})
	want := map[string]rosterVerdict{attempted: {"local", "reachable", "remote_reported"}}
	assertRosterTable(t, runRosterEvidence(t), want)
	assertRosterJSON(t, runRosterEvidence(t, "--output-format=json"), want)
	tr.responses[host.MethodWorkerList] = json.RawMessage(`{"workers":[]}`)
	assertRosterJSON(t, runRosterEvidence(t, "--json"), map[string]rosterVerdict{})
	echo.Status = "absent"
	tr.responses[host.MethodWorkerList] = rosterListResponse(t, host.WorkerListResult{Workers: []host.WorkerListItem{echo}})
	want[attempted] = rosterVerdict{"local", "absent", "remote_reported"}
	assertRosterJSON(t, runRosterEvidence(t, "--json"), want)
}
