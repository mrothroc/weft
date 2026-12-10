//go:build darwin || linux

package unifieddispatch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func listHeld(c *crashCapture, id string, revision uint64) (public.WorkerProcessDrainStatus, bool) {
	t := c.f.t
	t.Helper()
	out, err := c.f.pub.CLI("worker", "list", "--json")
	if err != nil {
		t.Fatalf("declared drain inventory: %v %s", err, out)
	}
	var result host.WorkerListResult
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatal(err)
	}
	if result.ObservedAt == nil {
		t.Fatal("missing provider listing time")
	}
	for _, w := range result.Workers {
		for _, d := range w.ProcessDrains {
			if !selectsHold(d, id, revision) {
				continue
			}
			if d.TaskID != c.task {
				continue
			}
			if w.ProcessDrainMode != "hold_v1" || w.WorkerID != c.workerID || d.State != "held_unknown" || d.Drain == nil || d.Drain.State != "unknown" || d.HeldAt == nil || result.ObservedAt.Before(*d.HeldAt) || d.ObservedAt.IsZero() {
				t.Fatalf("invalid held evidence/age: %+v", d)
			}
			if d.ExecutionCorrelation != "available" && d.ExecutionCorrelation != "unavailable" {
				t.Fatal("missing execution correlation availability")
			}
			if d.RunID != c.lease.Run.RunID || d.LeaseID != worker.LeaseID(c.lease.Run.Lease) {
				t.Fatal("hold task/run/lease mismatch")
			}
			return d, true
		}
	}
	return public.WorkerProcessDrainStatus{}, false
}

// selectsHold is this test's selector, not provider authority or drain proof.
func selectsHold(d public.WorkerProcessDrainStatus, id string, revision uint64) bool {
	return d.State != "invalid_entry" && d.HoldID != "" && d.HoldRevision > 0 && (id == "" || d.HoldID == id && d.HoldRevision == revision)
}

// successfulCalls counts accepted calls; allocator polls also include the typed
// no-work response, which proves an actual completed pass without a sleep.
func successfulCalls(t *testing.T, spool, method string) int {
	t.Helper()
	n := 0
	dirs, err := filepath.Glob(filepath.Join(spool, "provider-*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		if _, err := os.Stat(filepath.Join(dir, "responses")); os.IsNotExist(err) {
			continue
		}
		requests := map[string]bool{}
		for _, raw := range frames(t, filepath.Join(dir, "requests")) {
			var r struct {
				RequestID string `json:"request_id"`
				Method    string `json:"method"`
			}
			if err := json.Unmarshal(raw, &r); err != nil {
				t.Fatal(err)
			}
			if r.Method == method {
				requests[r.RequestID] = true
			}
		}
		for _, raw := range frames(t, filepath.Join(dir, "responses")) {
			var r struct {
				RequestID string          `json:"request_id"`
				Error     json.RawMessage `json:"error"`
			}
			if err := json.Unmarshal(raw, &r); err != nil {
				t.Fatal(err)
			}
			if requests[r.RequestID] && (method == "worker_lease" || len(r.Error) == 0 || string(r.Error) == "null") {
				n++
			}
		}
	}
	return n
}

type retainedAcquisition struct {
	ID, Run, Admission, Status, Generation string
	Attempt                                int
}

type retainedQueue struct {
	retainedAcquisition
	EffectState, EffectReason string
	EffectGrant, Expiry       string
}

func readRetained(c *crashCapture) retainedQueue {
	t := c.f.t
	t.Helper()
	var q retainedQueue
	var total int
	if err := c.f.pub.Env.DB.QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", c.task).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("new dispatch row: target rows=%d", total)
	}
	if err := c.f.pub.Env.DB.QueryRow(`SELECT id,run_id,admission_key,status,lease_generation,run_attempt,
		external_effect_recovery_state,COALESCE(external_effect_recovery_reason,''),
		COALESCE(external_effect_recovery_grant,''),COALESCE(lease_expires_at,'') FROM task_queue WHERE task_id=?`, c.task).
		Scan(&q.ID, &q.Run, &q.Admission, &q.Status, &q.Generation, &q.Attempt, &q.EffectState, &q.EffectReason, &q.EffectGrant, &q.Expiry); err != nil {
		t.Fatal(err)
	}
	return q
}

func schedulerHoldRelease(t *testing.T, binaries tools, native string) {
	t.Run("managed", func(t *testing.T) { testSchedulerHoldRelease(t, binaries, native, false) })
	t.Run("non_managed", func(t *testing.T) { testSchedulerHoldRelease(t, binaries, native, true) })
}

func testSchedulerHoldRelease(t *testing.T, binaries tools, native string, nonManaged bool) {
	var mode []string
	if nonManaged {
		mode = []string{"dedicated"}
	}
	c := prepareCrash(t, binaries, native, true, mode...)
	baseline := c.f.receiveBaseline()
	t.Cleanup(func() { c.f.assertRemote(baseline) })
	owned := ownedProcesses(t, c.epoch.Cmd.Process.Pid, nil)
	t.Cleanup(func() { cleanupProcesses(t, owned) })
	original := readRetained(c)
	if nonManaged && original.EffectState != "out_of_scope" {
		t.Fatal("dedicated predecessor was not classified as non-managed")
	}
	if err := c.epoch.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.epoch.Exited:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler hard kill did not join")
	}
	var held public.WorkerProcessDrainStatus
	e2eutil.WorkerConcurrencyWait(t, "hold selection: expired grant did not become held", func() bool { var ok bool; held, ok = listHeld(c, "", 0); return ok })
	// Exercise the test selector's optional-correlation control using the real
	// held record. This local projection never becomes provider evidence, a
	// command argument, or an invented wire reply. Release still uses the real
	// CLI listing unchanged; only hold id/revision may select it.
	projection := held
	projection.ExecutionID = ""
	projection.ExecutionCorrelation = "unavailable"
	if !selectsHold(projection, held.HoldID, held.HoldRevision) {
		t.Fatal("hold selection depends on optional execution correlation")
	}
	projection.State = "invalid_entry"
	if selectsHold(projection, held.HoldID, held.HoldRevision) {
		t.Fatal("invalid listing entry selected as hold")
	}
	// A real due reconcile/frontier cycle must dispatch independent ready work,
	// while retaining the original held acquisition without another target row.
	before := successfulCalls(t, c.f.spool, public.MethodSchedulerDispatchReconcile)
	control := c.f.task("held-slot frontier progress control")
	if out, err := c.f.pub.CLI("tasks", "update", "--task-id", control, "--update-fields", fmt.Sprintf(`{"release_id":%q}`, c.releaseID),
		"--release-addition-approved-by", "fixture operator", "--release-addition-reason", "exercise held-slot frontier progress"); err != nil {
		t.Fatalf("control scope %v %s", err, out)
	}
	e2eutil.WorkerConcurrencyWait(t, "no due reconcile/frontier progress", func() bool {
		var n int
		if err := c.f.pub.Env.DB.QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", control).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1 && successfulCalls(t, c.f.spool, public.MethodSchedulerDispatchReconcile) > before
	})
	heldRow := readRetained(c)
	if nonManaged {
		if heldRow != original {
			t.Fatalf("held task re-dispatched without release: %+v", heldRow)
		}
	} else {
		var originalGeneration string
		err := c.f.pub.Env.DB.QueryRow(`SELECT CAST(json_extract(external_effect_recovery_grant,'$.Generation') AS TEXT)
			FROM task_queue WHERE id=?`, original.ID).Scan(&originalGeneration)
		if err != nil || originalGeneration != original.Generation || heldRow.ID != original.ID || heldRow.Run != original.Run ||
			heldRow.Admission != original.Admission || heldRow.Attempt != original.Attempt || heldRow.Status != "leased" ||
			heldRow.Generation == original.Generation || heldRow.EffectState != "held" || heldRow.EffectReason != "unsettled_invocation" {
			t.Fatalf("managed task lost its original-grant custody: %+v, %v", heldRow, err)
		}
	}
	if _, ok := listHeld(c, held.HoldID, held.HoldRevision); !ok {
		t.Fatal("hold disappeared across due pass")
	}
	text, err := c.f.pub.CLI("worker", "list")
	if err != nil || !strings.Contains(string(text), "hold_id="+held.HoldID) || !strings.Contains(string(text), "age=") || !strings.Contains(string(text), "evidence=") {
		t.Fatalf("held evidence/age not rendered: %v %s", err, text)
	}
	cleanupProcesses(t, owned)
	const reason = "accept retained unknown drain in isolated capstone workspace"
	operation := uuid.NewString()
	release := func(rev uint64, op string) (string, string, int) {
		return c.f.start("worker", "release-hold", held.HoldID, "--expected-revision", strconv.FormatUint(rev, 10), "--reason", reason, "--request-id", op, "--json").wait(t)
	}
	out, stderr, code := release(held.HoldRevision+1, uuid.NewString())
	if code != 4 {
		t.Fatalf("stale revision accepted: exit=%d %s %s", code, out, stderr)
	}
	if _, ok := listHeld(c, held.HoldID, held.HoldRevision); !ok || readRetained(c) != heldRow {
		t.Fatal("stale release changed hold or queue")
	}
	out, stderr, code = release(held.HoldRevision, operation)
	if code != 0 {
		t.Fatalf("audited release exit=%d %s %s", code, out, stderr)
	}
	result, err := public.DecodeWorkerReleaseHoldResult([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	audit := result.Audit
	wantQueueEffect := "still_held"
	if nonManaged {
		wantQueueEffect = "requeued"
	}
	if result.Replayed || audit.AuditID == "" || audit.OperationID != operation || audit.Provider != held.Provider || audit.WorkerID != c.workerID || audit.HoldID != held.HoldID || audit.TaskID != c.task || audit.LeaseID != held.LeaseID || audit.RunID != held.RunID || audit.ExpectedHoldRevision != held.HoldRevision || audit.ResultingHoldRevision != held.HoldRevision+1 || audit.Actor != fmt.Sprintf("uid:%d", os.Geteuid()) || audit.ActorSource != "local_os_project_owner" || audit.Reason != reason || audit.RecordedAt.IsZero() || audit.Disposition != "operator_released_unproven" || audit.QueueEffect != wantQueueEffect {
		t.Fatalf("release audit mismatch: %+v", audit)
	}
	if !reflect.DeepEqual(audit.Snapshot.ProcessDrain, *held.Drain) || audit.Snapshot.FreshCensusState != "unavailable" || audit.Snapshot.UnavailableReason != "no_authenticated_engine_host_observer" {
		t.Fatal("release invented drain proof")
	}
	var storedAudit, storedReceipt string
	if err := c.f.pub.Env.DB.QueryRow("SELECT release_audit_id,release_receipt_json FROM worker_process_holds WHERE hold_id=?", held.HoldID).Scan(&storedAudit, &storedReceipt); err != nil {
		t.Fatal(err)
	}
	persisted, err := public.DecodeWorkerReleaseHoldResult([]byte(storedReceipt))
	if err != nil || storedAudit != audit.AuditID || !reflect.DeepEqual(persisted, result) {
		t.Fatalf("release audit not durable: %v", err)
	}
	assertReplay := func() {
		t.Helper()
		out, stderr, code := release(held.HoldRevision, operation)
		if code != 0 {
			t.Fatalf("replay %d %s %s", code, out, stderr)
		}
		again, err := public.DecodeWorkerReleaseHoldResult([]byte(out))
		if err != nil || !again.Replayed || !reflect.DeepEqual(again.Audit, audit) {
			t.Fatalf("replay changed immutable audit: %v %s", err, out)
		}
	}
	assertReplay()
	pending := readRetained(c)
	if !nonManaged {
		if pending != heldRow {
			t.Fatalf("process release changed effect custody: %+v", pending)
		}
	}
	if nonManaged && (pending.ID != original.ID || pending.Run != original.Run || pending.Admission != original.Admission || pending.Status != "pending" || pending.Generation == original.Generation) {
		t.Fatalf("release did not re-enable same fenced row: %+v", pending)
	}
	// Existing worktree isolation is explicit. Dedicated/persistent reuse would
	// correctly refuse unproven material; it is not used as a successor profile.
	configPath := filepath.Join(c.f.pub.Env.Root, ".weft", "daemon.yaml")
	config, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	e2eutil.WritePublicationFixture(t, configPath, string(config)+"\nworkspace_policy: worktree\n", 0600)
	// Hold the real completion-lock request AFTER acquisition. Release authorizes
	// allocation, not proof of process drain or completion-lock admission. Renewal
	// and the spare permit's polls remain active while this request is paused.
	gate := e2eutil.NewEngineBarrier(t, filepath.Join(c.f.pub.Observation, "replacement-gates.jsonl"))
	launcher := filepath.Join(t.TempDir(), "provider")
	e2eutil.WritePublicationFixture(t, launcher, "#!/bin/sh\nexport GO_WEFT_TEST_ISOLATED=1\nexec '"+native+"' -test.run '^TestUnifiedNativeProvider$'\n", 0700)
	raw, err := json.Marshal(map[string]any{"Binary": launcher, "Spool": c.f.spool, "PauseMethod": "daemon_lock", "PauseSocket": gate.Address})
	if err != nil {
		t.Fatal(err)
	}
	e2eutil.WritePublicationFixture(t, filepath.Join(c.f.pub.Env.Root, ".weft", "plugins", "weft-local", "bin", "weft-local.json"), string(raw), 0600)
	// Remove the independent control from acquisition eligibility through its
	// public task command; it has already proved completed frontier selection.
	if out, err := c.f.pub.CLI("tasks", "update", "--task-id", control, "--status", "cancelled"); err != nil {
		t.Fatalf("control cleanup %v %s", err, out)
	}
	replacement := e2eutil.StartWorkerConcurrencyEpoch(t, e2eutil.PublicationBinary(), c.f.pub.Env, "released-isolated", false, c.f.pub.ChildEnv...)
	if !nonManaged {
		poll := successfulCalls(t, c.f.spool, "worker_lease")
		e2eutil.WorkerConcurrencyWait(t, "replacement did not complete an allocation poll", func() bool {
			return successfulCalls(t, c.f.spool, "worker_lease") > poll
		})
		assertReplay()
		if row := readRetained(c); row != heldRow {
			t.Fatalf("replacement changed the held grant: %+v", row)
		}
		replacement.Stop()
		assertNativeGrantCount(t, c, heldRow, 0, false)
		c.scheduler.Stop(t)
		return
	}
	select {
	case event := <-gate.Events:
		var req transport.Request
		var lock host.LockParams
		if err := json.Unmarshal([]byte(event.Head), &req); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(req.Params, &lock); err != nil || lock.TaskID != c.task || lock.Lease == nil || lock.Lease.Token != original.ID {
			t.Fatalf("wrong post-acquisition barrier: %v %+v", err, lock)
		}
	case <-time.After(e2eutil.WorkerTerminalTimeout):
		t.Fatal("replacement did not reach post-acquisition barrier")
	}
	successor := readRetained(c)
	if successor.ID != original.ID || successor.Run != original.Run || successor.Admission != original.Admission || successor.Status != "leased" || successor.Attempt != original.Attempt+1 || successor.Generation == pending.Generation {
		t.Fatalf("not exactly one acquisition of retained row: %+v", successor)
	}
	assertReplay()
	poll := successfulCalls(t, c.f.spool, "worker_lease")
	e2eutil.WorkerConcurrencyWait(t, "replacement spare permit did not poll", func() bool { return successfulCalls(t, c.f.spool, "worker_lease") > poll })
	// The paused successor continues renewing while its spare permit polls.
	// Compare the acquired row and generation independently of that expiry.
	if q := readRetained(c); q.retainedAcquisition != successor.retainedAcquisition {
		t.Fatalf("replay caused second acquisition: %+v", q)
	}
	var live int
	if err := c.f.pub.Env.DB.QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND status IN ('pending','leased')", c.task).Scan(&live); err != nil || live != 1 {
		t.Fatalf("pending+leased=%d: %v", live, err)
	}
	assertNativeGrantCount(t, c, successor, 1, true)
	replacement.Stop()
	c.scheduler.Stop(t)
}

func assertNativeGrantCount(t *testing.T, c *crashCapture, successor retainedQueue, want int, dedicatedPredecessor bool) {
	t.Helper()
	count := 0
	dirs, err := filepath.Glob(filepath.Join(c.f.spool, "provider-*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		methods := map[string]string{}
		for _, raw := range frames(t, filepath.Join(dir, "requests")) {
			var r transport.Request
			if err := json.Unmarshal(raw, &r); err != nil {
				t.Fatal(err)
			}
			methods[r.RequestID] = r.Method
			if r.Method == "worker_register" {
				var p host.WorkerRegisterParams
				if err := json.Unmarshal(r.Params, &p); err != nil {
					t.Fatal(err)
				}
				expected := public.ProcessDrainWorkspaceLeaseIsolated
				if dedicatedPredecessor && dir == c.providerDir {
					expected = public.ProcessDrainWorkspacePersistentRoot
				}
				if p.Identity.Labels[public.ProcessDrainWorkspaceLabel] != expected {
					t.Fatal("registration did not advertise the selected workspace")
				}
			}
		}
		for _, raw := range frames(t, filepath.Join(dir, "responses")) {
			var r transport.Response
			if err := json.Unmarshal(raw, &r); err != nil {
				t.Fatal(err)
			}
			if methods[r.RequestID] != "worker_lease" || r.Error != nil {
				continue
			}
			wire, err := public.DecodeWorkerLease(r.Result)
			if err != nil {
				t.Fatal(err)
			}
			lease := wire.ToTaskLease()
			if lease.TaskID == c.task && lease.Run.Attempt > c.lease.Run.Attempt {
				count++
				if lease.LeaseToken != c.lease.LeaseToken || lease.LeaseGeneration != successor.Generation {
					t.Fatal("multiple successor rows/generations")
				}
			}
		}
	}

	if count != want {
		t.Fatalf("successor grant count=%d, want %d", count, want)
	}
}
