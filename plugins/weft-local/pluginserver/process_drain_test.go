package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestProcessHoldEntryRefusalSettlement(t *testing.T) {
	origin := public.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
	for _, arm := range []string{"empty", "launch_contradicts_proof", "unproven"} {
		t.Run(arm, func(t *testing.T) {
			f := newTerminalLockFixtureWithCapacity(t, newExecutionMutationAudit(), "", 1, &origin)
			f.lock()
			task, err := f.b.snapshotBinding().taskSvc.Create(t.Context(), model.CreateTask{ProjectID: f.task().ProjectID, Title: "queued successor", Status: string(model.TaskStatusTodo)})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.b.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, RawPayload: f.payload}); err != nil {
				t.Fatal(err)
			}
			binding := f.capture().binding
			if arm != "empty" {
				redispatchRaceMustCall(t, f.b.handleProcessRecord, public.WorkerProcessRecordParams{
					Version: 1, Binding: binding, Host: origin,
					Record: public.ProcessLaunchRecord{Nonce: "fixture-pending-launch", Phase: "launch_pending"},
				})
			}
			drain := &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{}, Reason: "no_engine_launch"}
			if arm == "unproven" {
				drain.State, drain.Reason = "unknown", "process_drain_unconfirmed"
			}
			params := public.WorkerFailParams{WorkerExecutionBinding: redispatchRaceBinding(f.lease), LeaseToken: f.lease.LeaseToken, Reason: "PROGRESS_REPORT_REFUSED", ProcessDrain: drain}
			_, err = f.b.handleFail(t.Context(), redispatchRaceJSON(t, params))
			wantRefused := arm == "launch_contradicts_proof"
			if (err != nil) != wantRefused {
				t.Fatalf("terminal error=%v, want refusal=%t", err, wantRefused)
			}
			if wantRefused {
				var conflict *transport.ProtocolError
				if !errors.As(err, &conflict) || conflict.ErrorKind() != public.ErrorKindProcessHoldConflict || f.capture().settled {
					t.Fatalf("pending launch did not cause an unsettled process custody conflict: %v", err)
				}
			}
			raw := redispatchRaceMustCall(t, f.b.handleWorkerList, host.WorkerListParams{IncludeProcessDrains: true, IncludeProcessRecovery: true})
			result, err := host.DecodeWorkerListResultForRecovery(raw)
			if err != nil {
				t.Fatal(err)
			}
			var listed []public.WorkerProcessDrainStatus
			for _, worker := range result.Workers {
				listed = append(listed, worker.ProcessDrains...)
			}
			if arm == "unproven" {
				if len(listed) != 1 || listed[0].State != "held_unknown" || listed[0].Drain == nil || listed[0].Drain.Reason != "process_drain_unconfirmed" {
					t.Fatalf("missing held drain: %+v", listed)
				}
			} else if len(listed) != 0 {
				t.Fatalf("unexpected process holds: %+v", listed)
			}
			raw, err = f.b.handleLease(t.Context(), redispatchRaceJSON(t, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: origin, RunContractVersion: host.RunContractVersion}))
			if arm != "empty" {
				var refused *transport.ProtocolError
				if !errors.As(err, &refused) || refused.Code != host.CodeNoTasks {
					t.Fatalf("held grant admitted a successor or returned an unexpected error: %s %v", raw, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			next, err := public.DecodeWorkerLease(raw)
			if err != nil {
				t.Fatal(err)
			}
			if next.TaskID != task.ID {
				t.Fatalf("next leased task=%q, want %q", next.TaskID, task.ID)
			}
		})
	}
}

func TestProviderUnknownProcessDrainSettlement(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"fail", "escalate", "loss"} {
		for _, required := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: "-legacy", true: "-declared"}[required], func(t *testing.T) {
				f := newTerminalLockFixture(t, newExecutionMutationAudit())
				f.lock()
				// Simulate the immutable provider policy captured when this fixture grant
				// was allocated. Allocation itself is covered through the real leaser.
				if _, err := f.store.DB().Exec("UPDATE task_queue SET process_drain_hold_required=?", required); err != nil {
					t.Fatal(err)
				}
				d := &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}, Reason: "unavailable"}
				binding := redispatchRaceBinding(f.lease)
				var err error
				switch kind {
				case "fail":
					_, err = f.b.handleFail(context.Background(), redispatchRaceJSON(t, public.WorkerFailParams{WorkerExecutionBinding: binding, LeaseToken: f.lease.LeaseToken, Reason: "EXECUTION_TIMEOUT", ProcessDrain: d}))
				case "escalate":
					_, err = f.b.handleEscalate(context.Background(), redispatchRaceJSON(t, public.WorkerEscalateParams{WorkerExecutionBinding: binding, LeaseToken: f.lease.LeaseToken, Event: executor.EscalationEvent{TaskID: f.taskID, Reason: executor.EscalationReasonHumanReviewRequest, Question: "choose"}, ProcessDrain: d}))
				case "loss":
					_, err = f.b.handleLeaseLost(context.Background(), redispatchRaceJSON(t, public.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: f.lease.ExecutionID, TaskID: f.taskID, Lease: *binding.Lease, Reason: executor.LeaseLossExpired, ObservedAt: time.Now().UTC()}, ProcessDrain: d}))
				}

				if err != nil {
					t.Fatal(err)
				}
				holds, err := f.store.ListProcessHolds(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				want := 0
				if required {
					want = 1
				}
				if len(holds) != want {
					t.Fatalf("unknown settlement lost debt: holds=%d want=%d", len(holds), want)
				}
				if required {
					h := holds[0]
					if h.ExecutionID != f.lease.ExecutionID || h.Lease != *binding.Lease || h.RunID != f.lease.Run.RunID {
						t.Fatal("hold lost exact acquisition")
					}
					var n int
					if err := f.store.DB().QueryRow("SELECT count(*) FROM task_completion_locks WHERE task_id=?", f.taskID).Scan(&n); err != nil || n != 1 {
						t.Fatal("unknown settlement released lock", err)
					}
				}
			})
		}
	}
}

func TestProcessDrainInvalidProofRefusedBeforeProviderMutation(t *testing.T) {
	f := newBindingCharacterizationFixture(t)
	invalid := &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{}}
	for _, tc := range []struct {
		params  any
		handler func(json.RawMessage) error
	}{
		{public.WorkerFailParams{LeaseToken: "missing-lease", Reason: "EXECUTION_TIMEOUT", ProcessDrain: invalid}, func(raw json.RawMessage) error { _, err := f.b.handleFail(t.Context(), raw); return err }},
		{public.WorkerEscalateParams{LeaseToken: "missing-lease", ProcessDrain: invalid}, func(raw json.RawMessage) error { _, err := f.b.handleEscalate(t.Context(), raw); return err }},
		{public.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: "execution", TaskID: "task", Lease: executor.LeaseRef{Token: "missing-lease", Generation: "generation"}, Reason: executor.LeaseLossExpired}, ProcessDrain: invalid}, func(raw json.RawMessage) error { _, err := f.b.handleLeaseLost(t.Context(), raw); return err }},
	} {
		raw, err := json.Marshal(tc.params)
		if err != nil {
			t.Fatal(err)
		}
		err = tc.handler(raw)
		var refusal *transport.ProtocolError
		if !errors.As(err, &refusal) || refusal.Code != public.CodeInvalidParams {
			t.Fatalf("proof reached authority/storage before full decode: %v", err)
		}
	}
}

func TestProcessHoldSchedulerRetirementBeforeLoss(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		for _, lock := range []bool{false, true} {
			for _, fault := range []bool{false, true} {
				t.Run(fmt.Sprintf("cancel=%v/lock=%v/fault=%v", cancel, lock, fault), func(t *testing.T) {
					f, r, b, lease, selected := schedulerAcceptedWorker(t)
					binding := redispatchRaceBinding(lease)
					if lock {
						redispatchRaceMustCall(t, b.handleExecutionLock, host.LockParams{WorkerExecutionBinding: binding, TaskID: lease.TaskID, LockerID: b.ownerID()})
					}
					if _, err := f.store.DB().Exec("UPDATE task_queue SET process_drain_hold_required=1 WHERE run_id=?", lease.Run.RunID); err != nil {
						t.Fatal(err)
					}
					read := public.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, RunID: lease.Run.RunID, Limit: 1}
					raw, err := json.Marshal(read)
					if err != nil {
						t.Fatal(err)
					}
					before, err := r.HandleRequest(t.Context(), "read", "daemon", public.MethodSchedulerDispatchReconcile, raw)
					if err != nil {
						t.Fatal(err)
					}
					snap, err := public.DecodeSchedulerDispatchReconcileResult(before)
					if err != nil || len(snap.Observations) != 1 {
						t.Fatal("missing scheduler observation", err)
					}
					if fault {
						if _, err := f.store.DB().Exec(`CREATE TRIGGER refuse_process_debt AFTER INSERT ON worker_process_holds BEGIN SELECT RAISE(ABORT,'injected debt rollback'); END`); err != nil {
							t.Fatal(err)
						}
					}
					if cancel {
						o := snap.Observations[0]
						command := public.SchedulerDispatchCancelParams{Version: 1, Origin: o.Transfer.Origin, Target: &public.DispatchLifecycleReadParams{Version: 1, Binding: o.Lifecycle.Binding, Handle: o.Lifecycle.Handle, ExpectedProviderNamespace: selected.ProviderNamespace}, EffectID: "cancel-before-loss"}
						command.CommandDigest, err = public.SchedulerDispatchCancelDigest(command)
						if err != nil {
							t.Fatal(err)
						}
						raw, err = json.Marshal(command)
						if err != nil {
							t.Fatal(err)
						}
						_, err = r.HandleRequest(t.Context(), "cancel", "daemon", public.MethodSchedulerDispatchCancel, raw)
					} else {
						if _, err = f.store.DB().Exec("UPDATE task_queue SET lease_expires_at='2000-01-01T00:00:00.000000000Z' WHERE run_id=?", lease.Run.RunID); err != nil {
							t.Fatal(err)
						}
						_, err = r.HandleRequest(t.Context(), "reconcile", "daemon", public.MethodSchedulerDispatchReconcile, raw)
					}
					if fault {
						if err == nil {
							t.Fatal("retirement ignored debt write failure")
						}
						holds, e := f.store.ListProcessHolds(t.Context())
						if e != nil || len(holds) != 0 {
							t.Fatal("failed debt write survived", e)
						}
						var status, generation string
						if e := f.store.DB().QueryRow("SELECT status,CAST(lease_generation AS TEXT) FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&status, &generation); e != nil || status != "leased" || generation != lease.LeaseGeneration {
							t.Fatal("retirement discarded grant on debt failure", e)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					holds, err := f.store.ListProcessHolds(t.Context())
					if err != nil || len(holds) != 1 {
						t.Fatalf("retirement discarded acquisition before loss: holds=%d err=%v", len(holds), err)
					}
					if !cancel {
						// AC 9: an indefinite hold is not an immediately due
						// recoverable lease. Re-advertising its past expiry
						// makes a single scheduler pass spin forever.
						projected, e := r.HandleRequest(t.Context(), "held-read", "daemon", public.MethodSchedulerDispatchReconcile, raw)
						if e != nil {
							t.Fatal(e)
						}
						heldView, e := public.DecodeSchedulerDispatchReconcileResult(projected)
						if e != nil || heldView.NextDue != nil {
							t.Fatalf("held acquisition retains expired recovery deadline: due=%v err=%v", heldView.NextDue, e)
						}
					}
					h := holds[0]
					if h.RunID != lease.Run.RunID || h.Attempt != lease.Run.Attempt || h.Lease != *binding.Lease || h.CapacityState != "held" {
						t.Fatal("wrong retained acquisition")
					}
					// Loss follows the winning retirement. It cannot erase or duplicate custody.
					_, err = schedulerWorkerCall(t, b.handleLeaseLost, public.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: *binding.Lease, Reason: executor.LeaseLossExpired, ObservedAt: time.Now().UTC()}})
					if err != nil {
						t.Fatal("late loss", err)
					}
					holds, err = f.store.ListProcessHolds(t.Context())
					if err != nil || len(holds) != 1 || holds[0].ID != h.ID {
						t.Fatal("late loss changed debt", err)
					}

					var seq int
					var schema, path string
					if err := f.store.DB().QueryRow("PRAGMA database_list").Scan(&seq, &schema, &path); err != nil {
						t.Fatal(err)
					}
					if err := f.store.Close(); err != nil {
						t.Fatal(err)
					}
					opened, err := storeinit.OpenSQLite(path, selected.RepoRoot, false)
					if err != nil {
						t.Fatal(err)
					}
					reopened := opened.(*sqlite.SQLiteStore)
					defer func() { _ = reopened.Close() }()
					recovered, err := reopened.GetProcessHold(t.Context(), h.ID)
					if err != nil || recovered.Revision != h.Revision || recovered.CapacityState != "held" {
						t.Fatal("restart lost debt", err)
					}
					leaser := sqlite.NewSQLiteTaskLeaserWithProjectRoot(reopened.DB(), b.ownerID(), selected.RepoRoot, []string{"engine"})
					if err := leaser.ConfigureProcessDrainPolicy("weft-local", 1); err != nil {
						t.Fatal(err)
					}
					if err := leaser.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "after-restart", ProjectRoot: selected.RepoRoot, RawPayload: json.RawMessage(`{"required_engine":"engine"}`)}); err != nil {
						t.Fatal(err)
					}
					if _, err := leaser.LeaseTask(t.Context()); !errors.Is(err, sqlite.ErrQueueEmpty) {
						t.Fatal("restart over-admitted held capacity", err)
					}
				})
			}
		}
	}
}

func TestProcessHoldTerminalRollback(t *testing.T) {
	t.Parallel()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	f.lock()
	if _, err := f.store.DB().Exec("UPDATE task_queue SET process_drain_hold_required=1"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`CREATE TRIGGER refuse_terminal BEFORE UPDATE OF status ON task_queue WHEN NEW.status='failed' BEGIN SELECT RAISE(ABORT,'injected terminal rollback'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := f.b.handleFail(t.Context(), redispatchRaceJSON(t, public.WorkerFailParams{WorkerExecutionBinding: redispatchRaceBinding(f.lease), LeaseToken: f.lease.LeaseToken, Reason: "EXECUTION_TIMEOUT"}))
	if err == nil {
		t.Fatal("terminal write fault ignored")
	}
	holds, e := f.store.ListProcessHolds(t.Context())
	if e != nil || len(holds) != 0 {
		t.Fatal("hold leaked failed transaction", e)
	}
	var status string
	if err := f.store.DB().QueryRow("SELECT status FROM task_queue WHERE run_id=?", f.lease.Run.RunID).Scan(&status); err != nil || status != "leased" {
		t.Fatal("rollback lost old grant", err)
	}
}

func TestProcessHoldTerminalProofAndExactRedelivery(t *testing.T) {
	t.Parallel()
	for _, proof := range []bool{false, true} {
		t.Run(fmt.Sprint(proof), func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit())
			f.lock()
			if _, err := f.store.DB().Exec("UPDATE task_queue SET process_drain_hold_required=1"); err != nil {
				t.Fatal(err)
			}
			d := &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}}
			if proof {
				d.State = "proven_drained"
				d.Evidence = []execproc.ProcessEvidence{{Nonce: "known", NotStarted: true, DrainKnown: true}}
			}
			p := public.WorkerFailParams{WorkerExecutionBinding: redispatchRaceBinding(f.lease), LeaseToken: f.lease.LeaseToken, Reason: "EXECUTION_TIMEOUT", ProcessDrain: d}
			raw := redispatchRaceJSON(t, p)
			for range 2 {
				if _, err := f.b.handleFail(t.Context(), raw); err != nil {
					t.Fatal(err)
				}
			}
			holds, err := f.store.ListProcessHolds(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if proof {
				want = 0
			}
			if len(holds) != want {
				t.Fatal("proof or replay changed capacity")
			}
			var locks int
			if err := f.store.DB().QueryRow("SELECT count(*) FROM task_completion_locks").Scan(&locks); err != nil || locks != want {
				t.Fatal("proof or replay changed lock", err)
			}
			p.Reason = "changed terminal payload"
			if _, err := f.b.handleFail(t.Context(), redispatchRaceJSON(t, p)); err == nil {
				t.Fatal("changed canonical report accepted as replay")
			}
		})
	}
}

func TestProcessHoldRegistrationPolicyIsProviderDerived(t *testing.T) {
	t.Parallel()
	for _, declared := range []bool{false, true} {
		t.Run(fmt.Sprint(declared), func(t *testing.T) {
			s, root := newEscalateCrashStore(t)
			audit := newExecutionMutationAudit()
			t.Cleanup(func() { audit.check(t) })
			b := audit.track(t, newEscalateCrashBackend(t, s, root))
			b.processDrainDeclared = declared // Inject the provider declaration, never a worker label.
			redispatchRaceMustCall(t, b.handleRegister, host.WorkerRegisterParams{Identity: worker.WorkerIdentity{WorkerID: "policy-worker", Engines: []string{"engine"}, Labels: map[string]string{worker.ProjectRootLabel: root, public.CapabilityProcessDrainHold: "true"}}})
			if b.snapshotBinding().maxParallel != 1 {
				t.Fatal("existing zero MaxParallel default lost")
			}
			if err := b.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "policy-task", ProjectRoot: root, RawPayload: json.RawMessage(`{"required_engine":"engine"}`)}); err != nil {
				t.Fatal(err)
			}
			raw := redispatchRaceMustCall(t, b.handleLease, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: host.WorkerRunContractVersion})
			lease, err := public.DecodeWorkerLease(raw)
			if err != nil {
				t.Fatal(err)
			}
			var required bool
			if err := s.DB().QueryRow("SELECT process_drain_hold_required FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&required); err != nil || required != declared {
				t.Fatalf("worker label influenced provider policy: flag=%v declared=%v err=%v", required, declared, err)
			}
		})
	}
}

func TestProcessHoldColdTerminalReceipt(t *testing.T) {
	t.Parallel()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	f.lock()
	if _, err := f.store.DB().Exec("UPDATE task_queue SET process_drain_hold_required=1"); err != nil {
		t.Fatal(err)
	}
	p := public.WorkerFailParams{WorkerExecutionBinding: redispatchRaceBinding(f.lease), LeaseToken: f.lease.LeaseToken, Reason: "EXECUTION_TIMEOUT"}
	raw := redispatchRaceJSON(t, p)
	if _, err := f.b.handleFail(t.Context(), raw); err != nil {
		t.Fatal(err)
	}
	cold := f.backend("worker")
	cold.processDrainDeclared = true // Simulate the serving declaration before activation.
	if _, err := cold.handleFail(t.Context(), raw); err != nil {
		t.Fatal("exact retained receipt refused after backend restart", err)
	}
	p.Reason = "changed after restart"
	if _, err := cold.handleFail(t.Context(), redispatchRaceJSON(t, p)); err == nil {
		t.Fatal("cold receipt accepted changed canonical report")
	}
	holds, err := f.store.ListProcessHolds(t.Context())
	if err != nil || len(holds) != 1 || holds[0].Revision != 1 || holds[0].CapacityState != "held" {
		t.Fatal("receipt replay altered debt", err)
	}
}

func TestProcessHoldPositiveLossDoesNotBecomeCrashHold(t *testing.T) {
	t.Parallel()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	f.lock()
	if _, err := f.store.DB().Exec("UPDATE task_queue SET process_drain_hold_required=1"); err != nil {
		t.Fatal(err)
	}
	binding := redispatchRaceBinding(f.lease)
	d := &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "known", NotStarted: true, DrainKnown: true}}}
	if _, err := f.b.handleLeaseLost(t.Context(), redispatchRaceJSON(t, public.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: f.lease.ExecutionID, TaskID: f.taskID, Lease: *binding.Lease, Reason: executor.LeaseLossExpired, ObservedAt: time.Now().UTC()}, ProcessDrain: d})); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec("UPDATE task_queue SET lease_expires_at='2000-01-01T00:00:00.000000000Z'"); err != nil {
		t.Fatal(err)
	}
	l := sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(), "worker", f.root, []string{"engine"})
	if err := l.ConfigureProcessDrainPolicy("weft-local", 1); err != nil {
		t.Fatal(err)
	}
	if err := l.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "next-after-positive-loss", ProjectRoot: f.root, RawPayload: json.RawMessage(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.LeaseTask(t.Context()); err != nil {
		t.Fatal("accepted positive loss later consumed capacity", err)
	}
	holds, err := f.store.ListProcessHolds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range holds {
		if h.CapacityState == "held" {
			t.Fatal("accepted positive loss downgraded to unknown")
		}
	}
}

func TestProcessHoldLegacyLossDoesNotInterpretUnusedAttemptMetadata(t *testing.T) {
	f, _, old, lease, selected := schedulerAcceptedWorker(t)
	audit := newExecutionMutationAudit()
	audit.track(t, old)
	t.Cleanup(func() { audit.check(t) })
	// This fixture models an acquisition from an undeclared provider. Token
	// activation changes the bundled default, so preserve that historical policy
	// explicitly on the grant and on the reopened backend instead of relying on
	// the shipped manifest being undeclared forever.
	result, err := f.store.DB().Exec("UPDATE task_queue SET process_drain_hold_required=0 WHERE id=? AND lease_generation=?", lease.LeaseToken, lease.LeaseGeneration)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		t.Fatalf("legacy grant fixture not selected: rows=%d err=%v", changed, err)
	}

	if _, err := f.store.DB().Exec(`UPDATE work_sessions SET metadata_json=json_set(metadata_json,'$.run_attempt','legacy-nonnumeric') WHERE task_id=? AND json_extract(metadata_json,'$.lease_execution_id')=?`, lease.TaskID, lease.ExecutionID); err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(selected.RepoRoot))
	if err != nil {
		t.Fatal(err)
	}
	cold, err := newTestDaemonWorkerBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	audit.track(t, cold)
	cold.processDrainDeclared = false
	redispatchRaceMustCall(t, cold.handleRegister, bindingRegisterParams(old.ownerID(), selected.RepoRoot))
	_, err = schedulerWorkerCall(t, cold.handleLeaseLost, public.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: lease.Run.Lease, Reason: executor.LeaseLossExpired, ObservedAt: time.Now().UTC()}})
	if err != nil {
		t.Fatal("undeclared legacy loss started interpreting unused attempt metadata", err)
	}
	holds, err := f.store.ListProcessHolds(t.Context())
	if err != nil || len(holds) != 0 {
		t.Fatal("legacy loss created custody", err)
	}
}

func TestProcessHoldLossReceiptRemainsExact(t *testing.T) {
	t.Parallel()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	f.lock()
	binding := redispatchRaceBinding(f.lease)
	p := public.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: f.lease.ExecutionID, TaskID: f.taskID, Lease: *binding.Lease, Reason: executor.LeaseLossExpired, ObservedAt: time.Now().UTC()}, ProcessDrain: &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}}}
	for range 2 {
		if _, err := f.b.handleLeaseLost(t.Context(), redispatchRaceJSON(t, p)); err != nil {
			t.Fatal("exact loss replay refused", err)
		}
	}
	// AC 9: terminal precedence must not let a loss receipt replace its
	// original evidence. Only a selected terminal report suppresses late loss.
	p.ProcessDrain.Reason = "changed observation"
	if _, err := f.b.handleLeaseLost(t.Context(), redispatchRaceJSON(t, p)); err == nil {
		t.Fatal("changed loss evidence accepted as exact replay")
	}
}

func TestTerminalProcessDrainCapabilityAndBindingMatrix(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		declared bool
		id       string
		refuse   bool
	}{
		{"legacy-empty", false, "", false},
		{"legacy-unknown", false, "unknown", false},
		{"legacy-valid", false, "valid", false},
		{"declared-empty", true, "", true},
		{"declared-unknown", true, "unknown", true},
		{"declared-valid", true, "valid", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			// AC 9 ruling A: undeclared settlement is unchanged; declared
			// custody requires the exact captured acquisition, never silent loss.
			f := newTerminalLockFixture(t, newExecutionMutationAudit(), row.declared)
			id := row.id
			if id == "valid" {
				id = f.lease.ExecutionID
			}
			ctx, done := f.b.beginWorkerRequest(t.Context())
			defer done()
			params := public.WorkerFailParams{WorkerExecutionBinding: redispatchRaceBinding(f.lease), LeaseToken: f.lease.LeaseToken, Reason: "test failure"}
			var retentionErr error
			_, err := f.b.mutateExecution(ctx, redispatchRaceJSON(t, params), "fail", func(scoped *daemonWorkerBackend, ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
				_, retentionErr = scoped.retainTerminalProcessDrain(ctx, id, nil)
				return nil, retentionErr
			})
			if row.refuse {
				var protocol *transport.ProtocolError
				if err == nil || !errors.As(retentionErr, &protocol) || protocol.Code != public.CodeInvalidParams {
					t.Fatalf("declared missing binding must refuse with INVALID_PARAMS: retention=%v outer=%v", retentionErr, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			holds, err := f.store.ListProcessHolds(t.Context())
			want := 0
			if row.name == "declared-valid" {
				want = 1
			}
			if err != nil || len(holds) != want {
				t.Fatalf("holds=%d want=%d err=%v", len(holds), want, err)
			}
		})
	}
}

func TestProcessHoldColdLossCopiesAuthoritativeRun(t *testing.T) {
	f, _, old, lease, selected := schedulerAcceptedWorker(t)
	audit := newExecutionMutationAudit()
	audit.track(t, old)
	t.Cleanup(func() { audit.check(t) })
	// Session annotations are correlation, not run identity authority. Recover
	// the original binding from the exact stored grant, never from these values.
	if _, err := f.store.DB().Exec(`UPDATE work_sessions SET metadata_json=json_set(metadata_json,'$.run_id','untrusted-correlation','$.run_attempt','untrusted-attempt') WHERE task_id=? AND json_extract(metadata_json,'$.lease_execution_id')=?`, lease.TaskID, lease.ExecutionID); err != nil {
		t.Fatal(err)
	}
	cold := audit.track(t, newEscalateCrashBackend(t, f.store, selected.RepoRoot))
	redispatchRaceMustCall(t, cold.handleRegister, bindingRegisterParams(old.ownerID(), selected.RepoRoot))
	_, err := schedulerWorkerCall(t, cold.handleLeaseLost, public.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: lease.Run.Lease, Reason: executor.LeaseLossExpired, ObservedAt: time.Now().UTC()}})
	if err != nil {
		t.Fatal("cold loss failed to recover stored run", err)
	}
	holds, err := f.store.ListProcessHolds(t.Context())
	if err != nil || len(holds) != 1 || holds[0].RunID != lease.Run.RunID || holds[0].Attempt != lease.Run.Attempt || holds[0].Lease != lease.Run.Lease || holds[0].CapacityState != "held" {
		t.Fatal("cold loss lost authoritative acquisition", err)
	}
}
