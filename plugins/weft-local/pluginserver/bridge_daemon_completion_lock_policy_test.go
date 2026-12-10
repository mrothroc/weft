package pluginserver

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestDaemonWorker_LiveCompletionLockHolderCannotBeReclaimed(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{"worker", "other"} {
		t.Run(owner, func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit())
			f.lock()
			b := f.backend(owner)
			next := f.acquire(b)
			before := f.task()
			if _, err := b.handleExecutionLock(t.Context(), redispatchRaceJSON(t, f.lockParams(next, owner))); err == nil {
				t.Fatal("live holding acquisition was reclaimed")
			}
			after := f.task()
			if after.LockedBy != before.LockedBy || !after.UpdatedAt.Equal(before.UpdatedAt) {
				t.Fatal("live holding acquisition was reclaimed")
			}
		})
	}
}
func TestDaemonWorker_V55UnboundLockCannotCreateLegacyPair(t *testing.T) {
	t.Parallel()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	fresh := f.backend("worker")
	p := f.lockParams(f.lease, "worker")
	p.ExecutionID = ""
	p.Lease = nil
	if _, err := fresh.handleExecutionLock(t.Context(), redispatchRaceJSON(t, p)); err == nil {
		t.Fatal("post-v55 unbound lock created an unknown holding pair")
	}
	if f.task().LockedBy != "" {
		t.Fatal("post-v55 unbound lock created an unknown holding pair")
	}
}
func TestDaemonWorker_ReclaimFencePreservesQueueDisposition(t *testing.T) {
	testEffectExpiryVariants(t, testDaemonWorker_ReclaimFencePreservesQueueDisposition)
}

func testDaemonWorker_ReclaimFencePreservesQueueDisposition(t *testing.T, nonManaged bool) {
	// AC 9 legacy control: automatic regrant is only promised by an
	// undeclared provider. Declared crash grants instead remain held.

	for _, arm := range []string{"regrant", "reap", "same_row_regrant"} {
		t.Run(arm, func(t *testing.T) {
			kind := public.ExternalEffectWorkspaceManaged
			if nonManaged {
				kind = public.ExternalEffectWorkspaceProject // an expired tmpdir grant is held, not re-granted
			}
			f := newTerminalLockFixtureWithKind(t, newExecutionMutationAudit(), kind, false)
			f.lock()
			clock := &renewalClock{now: time.Now().UTC()}
			if err := f.b.ownerLeaser().ConfigureLeaseClock(time.Second, clock.read); err != nil {
				t.Fatal(err)
			}
			redispatchRaceMustCall(t, f.b.handleRenew, redispatchRaceBinding(f.lease))
			next := f.backend("other")
			if err := next.ownerLeaser().ConfigureLeaseClock(time.Hour, clock.read); err != nil {
				t.Fatal(err)
			}
			old := f.lease
			var successor public.WorkerLeaseResult
			if arm == "same_row_regrant" {
				clock.advance(time.Second)
				if !nonManaged {
					_, err := next.handleLease(t.Context(), redispatchRaceJSON(t, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion}))
					if err == nil || !strings.Contains(err.Error(), "NO_TASKS") {
						t.Fatalf("managed expiry admitted a replacement: %v", err)
					}
					assertEffectHoldReason(t, f.store, old.LeaseToken, "runtime_locator_missing")
					return
				}
				if err := json.Unmarshal(redispatchRaceMustCall(t, next.handleLease, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion}), &successor); err != nil {
					t.Fatal(err)
				}
			} else {
				successor = f.acquire(next)
				clock.advance(time.Second)
			}
			redispatchRaceMustCall(t, next.handleExecutionLock, f.lockParams(successor, "other"))
			if arm == "same_row_regrant" {
				if successor.LeaseToken != old.LeaseToken || successor.LeaseGeneration != "2" {
					t.Fatal("generation fence changed the successor grant")
				}
				return
			}
			if successor.LeaseToken == old.LeaseToken {
				t.Fatal("reclaim test requires different row")
			}
			var generation int64
			if err := f.store.DB().QueryRow(`SELECT lease_generation FROM task_queue WHERE id=?`, old.LeaseToken).Scan(&generation); err != nil || generation != 2 {
				t.Fatal("generation fence stranded the expired queue row")
			}
			c := f.backend("third")
			if err := c.ownerLeaser().ConfigureLeaseClock(time.Hour, clock.read); err != nil {
				t.Fatal(err)
			}
			if arm == "regrant" && !nonManaged {
				_, err := c.handleLease(t.Context(), redispatchRaceJSON(t, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion}))
				if err == nil || !strings.Contains(err.Error(), "NO_TASKS") {
					t.Fatalf("fenced managed row admitted a replacement: %v", err)
				}
			}
			if arm == "regrant" && nonManaged {
				var regrant public.WorkerLeaseResult
				if err := json.Unmarshal(redispatchRaceMustCall(t, c.handleLease, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion}), &regrant); err != nil {
					t.Fatal(err)
				}
				if regrant.LeaseToken != old.LeaseToken || regrant.LeaseGeneration != "3" {
					t.Fatal("generation fence stranded the expired queue row")
				}
				if _, err := c.handleExecutionLock(t.Context(), redispatchRaceJSON(t, f.lockParams(regrant, "third"))); err == nil {
					t.Fatal("live holding acquisition was reclaimed")
				}
				redispatchRaceMustCall(t, c.handleDecline, redispatchRaceBinding(regrant))
			}
			redispatchRaceMustCall(t, next.handleAck, daemonproto.LeaseTokenParams{WorkerExecutionBinding: redispatchRaceBinding(successor), LeaseToken: successor.LeaseToken})
			f.b = next
			f.lease = successor
			f.enterCheckedWork()
			if err := f.report(t.Context(), "complete"); err != nil {
				t.Fatal(err)
			}
			if _, err := c.handleLease(t.Context(), redispatchRaceJSON(t, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1})); err == nil || !strings.Contains(err.Error(), "NO_TASKS") {
				t.Fatalf("terminal reaper poll: %v", err)
			}
			var page struct {
				Items []map[string]any `json:"items"`
			}
			raw := f.read("list_queue")
			if err := json.Unmarshal(raw, &page); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, row := range page.Items {
				if row["queue_id"] == old.LeaseToken {
					found = true
					if !nonManaged {
						var effect, reason, original string
						var fence int64
						err := f.store.DB().QueryRow(`SELECT external_effect_recovery_state,external_effect_recovery_reason,
							CAST(json_extract(external_effect_recovery_grant,'$.Generation') AS TEXT),lease_generation
							FROM task_queue WHERE id=?`, old.LeaseToken).Scan(&effect, &reason, &original, &fence)
						if err != nil || effect != "held" || reason != "runtime_locator_missing" || original != old.LeaseGeneration || fence != generation ||
							row["state"] != "leased" || row["leased_at"] == nil || row["lease_holder"] == "" || row["terminal_at"] != nil {
							t.Fatalf("terminal reaper did not retain the original effect hold: state=%s reason=%s error=%v queue=%s", effect, reason, err, raw)
						}
						continue
					}
					if row["state"] != "terminal" || row["leased_at"] == nil || row["lease_holder"] == "" || row["terminal_at"] == nil {
						t.Fatalf("generation fence stranded the expired queue row: %s", raw)
					}
				}
			}
			if !found {
				t.Fatalf("generation fence stranded the expired queue row: %s", raw)
			}
		})
	}
}

func TestDaemonWorker_LegacyHolderFailsClosed(t *testing.T) {
	t.Parallel()
	for _, arm := range []string{"lock_admission", "terminal_W_absent_H_false", "terminal_W_absent_H_true"} {
		t.Run(arm, func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit())
			if arm == "lock_admission" {
				if _, err := f.store.DB().Exec(`UPDATE tasks SET locked_by='worker' WHERE id=?`, f.taskID); err != nil {
					t.Fatal(err)
				}
			} else {
				f.lock()
				if _, err := f.store.DB().Exec(`DELETE FROM task_completion_locks WHERE task_id=?`, f.taskID); err != nil {
					t.Fatal(err)
				}
				if arm == "terminal_W_absent_H_false" {
					f.b.mu.Lock()
					c := f.b.executions[f.lease.ExecutionID]
					c.lockHeld = false
					f.b.executions[f.lease.ExecutionID] = c
					f.b.mu.Unlock()
				}
			}
			before := f.task()
			var err error
			if arm == "lock_admission" {
				_, err = f.b.handleExecutionLock(t.Context(), redispatchRaceJSON(t, f.lockParams(f.lease, "worker")))
			} else {
				err = f.report(t.Context(), "complete")
			}
			if err == nil {
				t.Fatal("migration-era terminal cleared an unrecovered legacy lock")
			}
			path, pathErr := filepath.EvalSymlinks(f.root + "/escalate-crash.db")
			if pathErr != nil {
				t.Fatal(pathErr)
			}
			command, renderErr := legacyCompletionLockCommand(path, f.root, f.taskID, "worker", fmt.Sprintf("uid:%d", os.Geteuid()))
			if renderErr != nil {
				t.Fatal(renderErr)
			}
			if !strings.Contains(err.Error(), command) || !strings.Contains(err.Error(), "Stop every weft process") || !strings.Contains(err.Error(), "then restart workers") {
				t.Fatalf("legacy refusal omitted the concrete audited recovery command: %v", err)
			}
			after := f.task()
			if after.LockedBy != before.LockedBy || after.Status != before.Status || !after.UpdatedAt.Equal(before.UpdatedAt) {
				t.Fatal("legacy refusal changed task")
			}
		})
	}
}

func TestResumeRebindRestoresOnlyMatchingCompletionLock(t *testing.T) {
	t.Parallel()
	for _, arm := range []string{"own", "absent", "queue", "generation", "root", "locker", "locked_by"} {
		t.Run(arm, func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit())
			f.lock()
			cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: f.taskID, LeaseToken: f.lease.LeaseToken, LeaseGeneration: f.lease.LeaseGeneration, ExecutionID: f.lease.ExecutionID, WorkspacePath: t.TempDir(), GateNames: []string{"inspect"}})
			if err := sqlite.NewSQLiteCheckpointStore(f.store.DB()).SaveCheckpoint(t.Context(), cp); err != nil {
				t.Fatal(err)
			}
			query := ""
			switch arm {
			case "absent":
				query = `DELETE FROM task_completion_locks`
			case "queue":
				query = `UPDATE task_completion_locks SET queue_id='foreign'`
			case "generation":
				query = `UPDATE task_completion_locks SET lease_generation=lease_generation+1`
			case "root":
				query = `UPDATE task_completion_locks SET lease_root='/foreign'`
			case "locker":
				query = `UPDATE task_completion_locks SET locker_id='foreign'`
			case "locked_by":
				query = `UPDATE tasks SET locked_by='foreign'`
			}
			if query != "" {
				if _, err := f.store.DB().Exec(query); err != nil {
					t.Fatal(err)
				}
			}
			other := f.backend("worker")
			redispatchRaceMustCall(t, other.handleRenew, redispatchRaceBinding(f.lease))
			other.mu.Lock()
			held := other.executions[f.lease.ExecutionID].lockHeld
			other.mu.Unlock()
			if held != (arm == "own") {
				t.Fatal("foreign completion lock restored held permission")
			}
		})
	}
}

func TestLegacyCompletionLockRecoveryCommandQuotesIdentifiers(t *testing.T) {
	t.Parallel()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	holder := "W'; UPDATE tasks SET locked_by=''; --\n$(touch canary)"
	task := "T'\n$(touch canary)"
	command, err := legacyCompletionLockCommand(f.root+"/escalate-crash.db", f.root, task, holder, "operator'")
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(command, " weft ", " /bin/echo ", 1)
	out, err := exec.Command("/bin/sh", "-c", script).CombinedOutput()
	if err != nil || !strings.Contains(string(out), holder) || !strings.Contains(string(out), task) {
		t.Fatalf("legacy recovery command changed hostile identifier bytes: %s %v", out, err)
	}
	if _, err := legacyCompletionLockCommand(f.root+"/escalate-crash.db", f.root, "T\x00", "W", "operator"); err == nil {
		t.Fatal("command accepted NUL")
	}
}
func TestLegacyCompletionLockRecoveryPinsActualDatabase(t *testing.T) {
	t.Parallel()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	path := f.root + "/escalate-crash.db"
	command, err := legacyCompletionLockCommand(path, f.root, "T", "W", "operator")
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(command, " weft ", " /bin/sh -c 'printf \"%s\" \"$WEFT_DB\"' -- ", 1)
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(), "WEFT_DB=/foreign/db")
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != path {
		t.Fatalf("legacy recovery command selected inherited WEFT_DB instead of the opened store: %s %v", out, err)
	}
}

func TestDaemonWorker_CompletionLockClearDecisionTable(t *testing.T) {
	t.Parallel()
	for _, terminal := range []bool{true, false} {
		for _, locker := range []string{"", "worker", "foreign"} {
			for _, record := range []string{"absent", "own", "foreign"} {
				for _, held := range []bool{true, false} {
					t.Run(fmt.Sprintf("terminal=%v/locker=%q/record=%s/held=%v", terminal, locker, record, held), func(t *testing.T) {
						f := newTerminalLockFixture(t, newExecutionMutationAudit())
						f.lock()
						if _, err := f.store.DB().Exec(`UPDATE tasks SET locked_by=? WHERE id=?`, locker, f.taskID); err != nil {
							t.Fatal(err)
						}
						switch record {
						case "absent":
							if _, err := f.store.DB().Exec(`DELETE FROM task_completion_locks`); err != nil {
								t.Fatal(err)
							}
						case "foreign":
							if _, err := f.store.DB().Exec(`UPDATE task_completion_locks SET queue_id='foreign'`); err != nil {
								t.Fatal(err)
							}
						}
						f.b.mu.Lock()
						c := f.b.executions[f.lease.ExecutionID]
						c.lockHeld = held
						f.b.executions[f.lease.ExecutionID] = c
						f.b.mu.Unlock()
						before := f.task()
						allowed := locker == "" && record == "absent" || locker == "worker" && record == "own" && (held || terminal)
						var err error
						if terminal {
							err = f.report(t.Context(), "complete")
						} else {
							_, err = f.b.handleExecutionUnlock(t.Context(), redispatchRaceJSON(t, f.lockParams(f.lease, "worker")))
						}
						if (err == nil) != allowed {
							t.Fatalf("completion-lock clear decision mismatch: allowed=%v error=%v", allowed, err)
						}
						after := f.task()
						if !allowed && (after.LockedBy != before.LockedBy || after.Status != before.Status || !after.UpdatedAt.Equal(before.UpdatedAt)) {
							t.Fatal("refused terminal/ordinary clear changed task")
						}
						if allowed && record == "own" && held && after.LockedBy != "" {
							t.Fatal("owned completion lock not cleared")
						}
						if allowed && record == "own" && !held && after.LockedBy != "worker" {
							t.Fatal("terminal without held permission cleared own record")
						}
					})
				}
			}
		}
	}
}

func TestDaemonWorker_MutationGatePreservesRelockCapturePublication(t *testing.T) {
	t.Parallel()
	f, release, entered, unlockDone := beginUnpublishedTerminalUnlock(t)
	lockDone := make(chan error, 1)
	go func() {
		_, err := f.b.handleExecutionLock(context.Background(), redispatchRaceJSON(t, f.lockParams(f.lease, "worker")))
		lockDone <- err
	}()
	waitTerminalPublicationBoundary(t, f, entered, release)
	select {
	case <-entered:
		if err := <-lockDone; err != nil {
			close(release)
			t.Fatal(err)
		}
		lockDone = nil
	default:
	}
	close(release)
	if err := <-unlockDone; err != nil {
		t.Fatal(err)
	}
	if lockDone != nil {
		if err := <-lockDone; err != nil {
			t.Fatal(err)
		}
	}
	if !f.capture().lockHeld {
		t.Fatal("unpublished unlock overwrote successor lock capture")
	}
	if err := f.report(t.Context(), "complete"); err != nil {
		t.Fatal(err)
	}
	if f.task().LockedBy != "" {
		t.Fatal("reacquired completion lock retained after terminal")
	}
}

func TestDaemonWorker_ReclaimHeadroomRefusalIsActionable(t *testing.T) {
	t.Parallel()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	f.lock()
	clock := &renewalClock{now: time.Now().UTC()}
	if err := f.b.ownerLeaser().ConfigureLeaseClock(time.Second, clock.read); err != nil {
		t.Fatal(err)
	}
	redispatchRaceMustCall(t, f.b.handleRenew, redispatchRaceBinding(f.lease))
	next := f.backend("other")
	if err := next.ownerLeaser().ConfigureLeaseClock(time.Hour, clock.read); err != nil {
		t.Fatal(err)
	}
	successor := f.acquire(next)
	g := int64(math.MaxInt64 - 1)
	if _, err := f.store.DB().Exec(`UPDATE task_queue SET lease_generation=? WHERE id=?`, g, f.lease.LeaseToken); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`UPDATE task_completion_locks SET lease_generation=? WHERE task_id=?`, g, f.taskID); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	before := f.task()
	_, err := next.handleExecutionLock(t.Context(), redispatchRaceJSON(t, f.lockParams(successor, "other")))
	if err == nil {
		t.Fatal("completion-lock reclaim consumed the last regrant generation")
	}
	// The remedy is task-keyed (tasks get / list_queue --task-id); the refusal
	// names the holding lease by its public fingerprint, never the row-id token.
	leaseID := coreworker.LeaseID(executor.LeaseRef{Token: f.lease.LeaseToken, Generation: fmt.Sprint(g)})
	if strings.Contains(err.Error(), f.lease.LeaseToken) {
		t.Fatalf("headroom refusal leaked the lease token: %v", err)
	}
	for _, value := range []string{f.taskID, "worker", "lease=\"" + leaseID + "\"", fmt.Sprint(g), "leased", "requires 2 increments", "WEFT_DB=", "tasks get --task-id", "tasks list_queue --task-id", "coordinated maintenance", "bound locks cannot use legacy unlock"} {
		if !strings.Contains(err.Error(), value) {
			t.Fatalf("headroom refusal omitted actionable detail %q: %v", value, err)
		}
	}
	after := f.task()
	if after.LockedBy != before.LockedBy || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatal("headroom refusal changed holding pair")
	}
}

func TestDaemonWorker_V55UnboundUnlockCannotClearBoundPair(t *testing.T) {
	t.Parallel()
	for _, locker := range []string{"worker", "*coordinator*"} {
		t.Run(locker, func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit())
			f.lock()
			fresh := f.backend("worker")
			p := f.lockParams(f.lease, locker)
			p.ExecutionID = ""
			p.Lease = nil
			if _, err := fresh.handleExecutionUnlock(t.Context(), redispatchRaceJSON(t, p)); err == nil {
				t.Fatal("unbound unlock cleared a bound holding pair")
			}
			if f.task().LockedBy != "worker" {
				t.Fatal("unbound unlock cleared a bound holding pair")
			}
		})
	}
}
func TestDaemonWorker_V55StandaloneLockRequiresPrivateReceipt(t *testing.T) {
	t.Parallel()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.root))
	if err != nil {
		t.Fatal(err)
	}
	standalone, err := newTaskLockBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, bound := range []bool{false, true} {
		request := f.lockParams(f.lease, "worker")
		if !bound {
			request.ExecutionID = ""
			request.Lease = nil
		}
		if _, err := standalone.handleLock(t.Context(), redispatchRaceJSON(t, request)); err == nil {
			t.Fatal("standalone completion lock bypassed private admission receipt")
		}
	}
	if f.task().LockedBy != "" || f.task().ClaimedBy != "" {
		t.Fatal("standalone refusal changed task/claim")
	}
}

func TestDaemonWorker_SupersededHoldingGenerationReclaimsWithoutDoubleHolder(t *testing.T) {
	t.Parallel()
	testEffectExpiryVariants(t, testDaemonWorker_SupersededHoldingGenerationReclaimsWithoutDoubleHolder)
}

func testDaemonWorker_SupersededHoldingGenerationReclaimsWithoutDoubleHolder(t *testing.T, nonManaged bool) {
	// AC 9 legacy control: automatic regrant is only promised by an
	// undeclared provider. Declared crash grants instead remain held.

	kind := public.ExternalEffectWorkspaceManaged
	if nonManaged {
		kind = public.ExternalEffectWorkspaceProject // an expired tmpdir grant is held, not re-granted
	}
	f := newTerminalLockFixtureWithKind(t, newExecutionMutationAudit(), kind, false)
	f.lock()
	clock := &renewalClock{now: time.Now().UTC()}
	if err := f.b.ownerLeaser().ConfigureLeaseClock(time.Second, clock.read); err != nil {
		t.Fatal(err)
	}
	redispatchRaceMustCall(t, f.b.handleRenew, redispatchRaceBinding(f.lease))
	clock.advance(time.Second)
	newer := f.backend("newer")
	if err := newer.ownerLeaser().ConfigureLeaseClock(time.Hour, clock.read); err != nil {
		t.Fatal(err)
	}
	if !nonManaged {
		_, err := newer.handleLease(t.Context(), redispatchRaceJSON(t, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion}))
		if err == nil || !strings.Contains(err.Error(), "NO_TASKS") {
			t.Fatalf("managed expiry admitted a replacement: %v", err)
		}
		assertEffectHoldReason(t, f.store, f.lease.LeaseToken, "runtime_locator_missing")
		return
	}
	var regrant public.WorkerLeaseResult
	if err := json.Unmarshal(redispatchRaceMustCall(t, newer.handleLease, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion}), &regrant); err != nil {
		t.Fatal(err)
	}
	if regrant.LeaseToken != f.lease.LeaseToken || regrant.LeaseGeneration != "2" {
		t.Fatal("test did not supersede the holding generation")
	}
	contender := f.backend("contender")
	if err := contender.ownerLeaser().ConfigureLeaseClock(time.Hour, clock.read); err != nil {
		t.Fatal(err)
	}
	next := f.acquire(contender)
	if next.LeaseToken == regrant.LeaseToken {
		t.Fatal("test requires distinct live contender row")
	}
	if _, err := contender.handleExecutionLock(t.Context(), redispatchRaceJSON(t, f.lockParams(next, "contender"))); err != nil {
		t.Fatalf("superseded holding generation stranded live contender: %v", err)
	}
	before := f.task()
	if _, err := newer.handleExecutionLock(t.Context(), redispatchRaceJSON(t, f.lockParams(regrant, "newer"))); err == nil || !strings.Contains(err.Error(), "completion lock belongs to a live acquisition") {
		t.Fatalf("superseding grant created a second live lock holder: %v", err)
	}
	after := f.task()
	var row string
	var generation int64
	if err := f.store.DB().QueryRow(`SELECT queue_id,lease_generation FROM task_completion_locks WHERE task_id=?`, f.taskID).Scan(&row, &generation); err != nil {
		t.Fatal(err)
	}
	if after.LockedBy != "contender" || !after.UpdatedAt.Equal(before.UpdatedAt) || row != next.LeaseToken || fmt.Sprint(generation) != next.LeaseGeneration {
		t.Fatal("superseding grant created a second live lock holder")
	}
	var stored int64
	if err := f.store.DB().QueryRow(`SELECT lease_generation FROM task_queue WHERE id=?`, regrant.LeaseToken).Scan(&stored); err != nil || stored != 2 {
		t.Fatal("reclaim fenced an unrelated newer grant")
	}
}
