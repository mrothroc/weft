package daemoncontract_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func (f *nativeProducerFixture) write(query string, args ...any) {
	f.t.Helper()
	db, e := sql.Open("sqlite", filepath.Join(f.root, ".weft", "sdlc.db"))
	if e != nil {
		f.t.Fatal(e)
	}
	defer func() {
		if e := db.Close(); e != nil {
			f.t.Error(e)
		}
	}()
	if _, e = db.Exec(query, args...); e != nil {
		f.t.Fatal(e)
	}
}

// A readiness record is emitted only after the real Service accepted the run
// and the actual worker handler durably granted it. The parent owns and joins
// this exact test binary; no installed CLI or ambient worker is consulted.
func TestSchedulerProducer_CarryingPredecessorHelper(t *testing.T) {
	root := os.Getenv("WEFT_CARRYING_PREDECESSOR_ROOT")
	if root == "" {
		return
	}
	// AC 9: this owned child is the legacy recovery control too.
	restoreLegacy := legacyProviderManifest(t)
	t.Cleanup(restoreLegacy)
	producerPrivateHome(t)
	f := nativeProducerAtRoot(t, root)
	f.workspaceKind = os.Getenv("PREDECESSOR_WORKSPACE_KIND")
	f.pass(1)
	_, lease, _ := f.clockedLease(t, nil)
	if e := json.NewEncoder(os.Stdout).Encode(lease); e != nil {
		t.Fatal(e)
	}
	<-t.Context().Done()
	t.Fatal("owned predecessor ended without being killed")
}

func nativeKilledPredecessor(t *testing.T, f *nativeProducerFixture) executor.TaskLease {
	t.Helper()
	binary, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	// #nosec G702 -- re-exec this go-test-built binary with fixed argv; no shell or caller-selected executable.
	cmd := exec.Command(binary, "-test.run=^TestSchedulerProducer_CarryingPredecessorHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), "WEFT_CARRYING_PREDECESSOR_ROOT="+f.root, "PREDECESSOR_WORKSPACE_KIND="+f.workspaceKind)
	stdout, e := cmd.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	stderr, e := os.Create(filepath.Join(t.TempDir(), "predecessor.stderr"))
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if e := stderr.Close(); e != nil {
			t.Error(e)
		}
	}()
	cmd.Stderr = stderr
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	joined := false
	defer func() {
		if !joined {
			if e := cmd.Process.Kill(); e != nil && !errors.Is(e, os.ErrProcessDone) {
				t.Error(e)
			}
			<-waited
		}
	}()
	type readiness struct {
		lease executor.TaskLease
		err   error
	}
	ready := make(chan readiness, 1)
	go func() { var l executor.TaskLease; e := json.NewDecoder(stdout).Decode(&l); ready <- readiness{l, e} }()
	r := nativeAwait(t, ready)
	if r.err != nil || r.lease.Run.RunID == "" || r.lease.LeaseToken == "" {
		t.Fatalf("predecessor not ready: %+v %v", r.lease, r.err)
	}
	if e = cmd.Process.Kill(); e != nil {
		t.Fatal(e)
	}
	e = nativeAwait(t, waited)
	joined = true
	var killed *exec.ExitError
	if !errors.As(e, &killed) || cmd.ProcessState == nil || cmd.ProcessState.Success() {
		t.Fatalf("SIGKILL was not confirmed by Wait: %v", e)
	}
	return r.lease
}

func nativeRestartCase(t *testing.T) {
	testNativeEffectExpiryVariants(t, nativeRestartWithWorkspaceKind)
}

func nativeRestartWithWorkspaceKind(t *testing.T, nonManaged bool) {
	restoreLegacy := legacyProviderManifest(t)
	t.Cleanup(restoreLegacy)

	// AC 9 legacy control: only a pre-capability grant restores on expiry;
	// current declared crash grants remain held for explicit audited release.

	f := newNativeProducerFixture(t)
	if nonManaged {
		f.workspaceKind = "project_root"
	}
	id := f.task("dead predecessor claim")
	old := nativeKilledPredecessor(t, f)
	if old.TaskID != id || f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND status='leased'", id, old.Run.RunID) != 1 {
		t.Fatal("killed predecessor did not leave the exact durable claim")
	}
	slots, e := f.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), f.root)
	if e != nil || len(slots) != 1 {
		t.Fatalf("predecessor capacity %v %v", slots, e)
	}
	key := slots[0].ProviderAdmissionKey
	predecessor, e := f.plugin.Store().GetTask(t.Context(), id)
	if e != nil {
		t.Fatal(e)
	}
	// No wall-clock sleep: make the owned grant expired before constructing the
	// successor. The source reaper cannot recover pool task_queue acquisitions.
	expireNativePredecessor(f, old.LeaseToken, nonManaged)
	cold := nativeProducerAtRoot(t, f.root)
	cold.pass(1)
	if cold.capacity() != 1 {
		t.Fatal("recovery lost outstanding accepted run")
	}
	if !nonManaged {
		assertNativeExpiryHeld(t, cold, old, key)
		after, err := cold.plugin.Store().GetTask(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		// The predecessor only acquired the grant. It did not acknowledge
		// the task or enter the worker claim.
		if predecessor.Status != "todo" || predecessor.ClaimedBy != "" || after.Status != "todo" || after.ClaimedBy != "" {
			t.Fatalf("unacknowledged task = %q/%q before expiry and %q/%q after, want todo with no claimant",
				predecessor.Status, predecessor.ClaimedBy, after.Status, after.ClaimedBy)
		}
		assertNativeExpiryFenced(t, cold)
		return
	}
	if cold.count("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND admission_key=? AND status='pending' AND run_attempt=1", id, old.Run.RunID, key) != 1 || cold.count("SELECT count(*) FROM tasks WHERE id=? AND status='todo' AND claimed_by=''", id) != 1 {
		t.Fatal("FIRST successor pass failed to recover dead worker without replacing admission")
	}
	cold.workspaceKind = f.workspaceKind
	_, next, _ := cold.clockedLease(t, nil)
	if next.Run.RunID != old.Run.RunID || next.LeaseToken != old.LeaseToken || next.LeaseGeneration == old.LeaseGeneration || next.ExecutionID == old.ExecutionID {
		t.Fatalf("restart did not fence/reacquire same run: old=%+v next=%+v", old, next)
	}
	row, e := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")).ReadSchedulerCapacity(t.Context(), slots[0].Request.ReservationID)
	if e != nil || row.ProviderAdmissionKey != key || row.RunID != old.Run.RunID {
		t.Fatalf("restart changed durable identity: %+v %v", row, e)
	}
	t.Logf("owned predecessor pid exited via SIGKILL+Wait; FIRST successor pass recovered %s; stable admission=%s; generations=%s→%s", id, key, old.LeaseGeneration, next.LeaseGeneration)
}

func assertNativeExpiryHeld(t *testing.T, f *nativeProducerFixture, old executor.TaskLease, key string) {
	t.Helper()
	if f.count(`SELECT count(*) FROM task_queue WHERE id=? AND task_id=? AND run_id=? AND admission_key=?
		AND status='leased' AND external_effect_recovery_state='held' AND lease_generation>?
		AND external_effect_recovery_reason='runtime_origin_unverified'
		AND CAST(json_extract(external_effect_recovery_grant, '$.Generation') AS TEXT)=?
		AND json_extract(external_effect_recovery_grant, '$.Attempt')=run_attempt`,
		old.LeaseToken, old.TaskID, old.Run.RunID, key, old.LeaseGeneration, old.LeaseGeneration) != 1 {
		t.Fatal("original acquisition was not retained with runtime_origin_unverified")
	}
}

func assertManagedWithoutLocatorHeld(t *testing.T, db *sql.DB, token string) {
	t.Helper()
	var state, reason string
	err := db.QueryRow("SELECT external_effect_recovery_state,external_effect_recovery_reason FROM task_queue WHERE id=?", token).Scan(&state, &reason)
	if err != nil || state != "held" || reason != "runtime_locator_missing" {
		t.Fatalf("managed fixture effect custody = %s/%s, want held/runtime_locator_missing: %v", state, reason, err)
	}
}

func expireNativePredecessor(f *nativeProducerFixture, token string, nonManaged bool) {
	if !nonManaged {
		// Model the historical grant before durable origin capture.
		f.write("UPDATE task_queue SET process_drain_version=0, process_host_json=NULL WHERE id=?", token)
	}
	f.write("UPDATE task_queue SET lease_expires_at=? WHERE id=?", timefmt.Format(time.Now().UTC().Add(-time.Minute)), token)
}

func assertNativeExpiryFenced(t *testing.T, f *nativeProducerFixture) {
	t.Helper()
	b := f.registerLeaseWorker(t)
	if lease, err := b.LeaseTask(t.Context()); lease != nil || !errors.Is(err, executor.ErrNoTasks) {
		t.Fatalf("unclassified scheduler acquisition was re-granted: %v", err)
	}
}
