package pluginserver

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func schedulerPolicyReconcile(t *testing.T, f *redispatchFixture, selected daemonproto.SchedulerLeaseResult, run string) (daemonproto.SchedulerDispatchReconcileResult, error) {
	t.Helper()
	p := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, RunID: run, Limit: 1}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	// Reconstruct the provider; no notification cache or timer supplies evidence.
	raw, err = schedulerProjectionRegistry(t, producerSecondConnection(t, f)).HandleRequest(t.Context(), "recovery-policy", "daemon", daemonproto.MethodSchedulerDispatchReconcile, raw)
	if err != nil {
		return daemonproto.SchedulerDispatchReconcileResult{}, err
	}
	return daemonproto.DecodeSchedulerDispatchReconcileResult(raw)
}
func schedulerPolicyExpire(t *testing.T, f *redispatchFixture, run string) {
	t.Helper()
	if _, err := f.store.DB().Exec("UPDATE task_queue SET lease_expires_at=? WHERE run_id=?", timefmt.Format(time.Now().UTC().Add(-time.Minute)), run); err != nil {
		t.Fatal(err)
	}
}

func TestSchedulerProducer_AuditedRecovery(t *testing.T) {
	// AC 9 legacy control: only an undeclared grant may be restored by
	// expiry. Declared unknown grants are covered by the retained-hold tests.

	for _, failure := range []string{"none", "status_audit", "work_audit"} {
		t.Run(failure, func(t *testing.T) {
			f, _, _, lease, selected := schedulerAcceptedWorker(t, false)
			schedulerPolicyExpire(t, f, lease.Run.RunID)
			before, err := f.store.ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: lease.TaskID})
			if err != nil {
				t.Fatal(err)
			}
			if failure != "none" {
				table := "task_status_log"
				when := "NEW.to_status='todo'"
				if failure == "work_audit" {
					table = "work_logs"
					when = "NEW.event_type='release'"
				}
				if _, err = f.store.DB().Exec("CREATE TRIGGER refuse_recovery_audit BEFORE INSERT ON " + table + " WHEN " + when + " BEGIN SELECT RAISE(ABORT,'recovery audit refused'); END"); err != nil {
					t.Fatal(err)
				}
			}
			got, err := schedulerPolicyReconcile(t, f, selected, lease.Run.RunID)
			if failure != "none" {
				if err == nil {
					t.Fatalf("recovery committed despite %s refusal: %+v", failure, got)
				}
				f.assertLifecycle(t, lease.TaskID, "claimed", "scheduler-worker")
				var status string
				if err = f.store.DB().QueryRow("SELECT status FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&status); err != nil || status != "leased" {
					t.Fatalf("audit refusal fenced queue outside rollback: %s %v", status, err)
				}
				after, e := f.store.ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: lease.TaskID})
				if e != nil || !reflect.DeepEqual(before, after) {
					t.Fatalf("audit refusal left partial history: %+v %v", after, e)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			f.assertLifecycle(t, lease.TaskID, "todo", "")
			after, err := f.store.ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: lease.TaskID})
			if err != nil {
				t.Fatal(err)
			}
			if len(after) != len(before)+1 {
				t.Fatalf("release status audit delta=%d", len(after)-len(before))
			}
			if len(got.Observations) != 1 || got.Observations[0].Outcome != "" || got.Observations[0].Identity.State != "pending" {
				t.Fatalf("expiry invented terminal: %+v", got)
			}
			if _, err = schedulerPolicyReconcile(t, f, selected, lease.Run.RunID); err != nil {
				t.Fatal(err)
			}
			again, err := f.store.ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: lease.TaskID})
			if err != nil || !reflect.DeepEqual(after, again) {
				t.Fatalf("recovery replay repeated audit: %+v %v", again, err)
			}
		})
	}
}

func TestSchedulerProducer_RecoveryDiagnostics(t *testing.T) {
	for _, status := range []string{"completed", "failed"} {
		t.Run(status, func(t *testing.T) {
			f, _, _, lease, selected := schedulerAcceptedWorker(t)
			// Simulate an incomplete historical terminal row, never a provider report.
			if _, err := f.store.DB().Exec("UPDATE task_queue SET status=?,lease_expires_at=NULL WHERE run_id=?", status, lease.Run.RunID); err != nil {
				t.Fatal(err)
			}
			got, err := schedulerPolicyReconcile(t, f, selected, lease.Run.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Observations) != 1 {
				t.Fatalf("observations=%+v", got)
			}
			o := got.Observations[0]
			if o.Outcome != "" || o.Identity.State != "recovery" || o.RecoveryHold != "terminal_feedback_missing" {
				t.Fatalf("missing feedback fabricated terminal disposition: %+v", o)
			}
		})
	}
}

func TestSchedulerProducer_RecoveryMaterialPolicy(t *testing.T) {
	for _, kind := range []string{"audit", "artifact", "HUMAN_BLOCKED"} {
		t.Run(kind, func(t *testing.T) {
			f, _, backend, lease, selected := schedulerAcceptedWorker(t)
			root := t.TempDir()
			marker := filepath.Join(root, "evidence.json")
			material := []byte(`{"retained":"` + kind + `","original_output":"do not replay publication"}`)
			if err := os.WriteFile(marker, material, 0600); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Truncate(time.Second)
			cp := executor.GateCheckpoint{CommandID: "recovery-material", TaskID: lease.TaskID, LeaseToken: lease.LeaseToken, LeaseGeneration: lease.LeaseGeneration, ExecutionID: lease.ExecutionID, WorkspacePath: root, StageOutput: json.RawMessage(material), CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
			if kind == "HUMAN_BLOCKED" {
				cp.Invocations = []executor.GateInvocation{{ExplicitRunID: lease.Run.RunID, State: "review", GateName: "inspect", InputHash: "input", InvocationID: "human-invocation", Status: executor.GateInvocationHumanBlocked, Refusal: json.RawMessage(`{"code":"HUMAN_REQUIRED"}`), RefusedAt: &now}}
			}
			checkpoints := sqlite.NewSQLiteCheckpointStore(f.store.DB())
			if err := checkpoints.SaveCheckpoint(t.Context(), cp); err != nil {
				t.Fatal(err)
			}
			if kind == "HUMAN_BLOCKED" {
				bound := sqlite.NewLeaseCheckpointStore(backend.binding.leaser)
				ctx := executor.WithLeaseBinding(t.Context(), backend.executions[lease.ExecutionID].binding)
				if err := bound.DeleteCheckpoint(ctx, lease.TaskID); !errors.Is(err, executor.ErrCheckpointRetained) {
					t.Fatalf("worker removed blocked invocation: %v", err)
				}
			}
			beforeTask, err := f.store.GetTask(t.Context(), lease.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			before, err := checkpoints.LoadCheckpoint(t.Context(), lease.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			schedulerPolicyExpire(t, f, lease.Run.RunID)
			got, err := schedulerPolicyReconcile(t, f, selected, lease.Run.RunID)
			if err != nil {
				t.Fatal(err)
			}
			host := newSchedulerHostFixture(t, f)
			host.deps.AdmissionJournal = admissionstore.New(filepath.Join(selected.RepoRoot, "daemon.db"))
			if err = host.producer(t).Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if count, e := host.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), selected.RepoRoot); e != nil || count != 1 {
				t.Fatalf("material recovery freed accepted capacity: %d %v", count, e)
			}
			after, err := checkpoints.LoadCheckpoint(t.Context(), lease.TaskID)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("recovery rewrote %s checkpoint: before=%+v after=%+v error=%v", kind, before, after, err)
			}
			data, err := os.ReadFile(marker)
			if err != nil || string(data) != string(material) {
				t.Fatalf("recovery removed %s material: %q %v", kind, data, err)
			}
			if len(got.Observations) != 1 || got.Observations[0].Outcome != "" || got.Observations[0].Identity.Run.RunID != lease.Run.RunID {
				t.Fatalf("material recovery replaced admission or reported terminal: %+v", got)
			}
			// AC 9: declared crash expiry retains the original acquisition's
			// claim and material. Only proof or audited release can retire its debt.
			f.assertLifecycle(t, lease.TaskID, beforeTask.Status, beforeTask.ClaimedBy)
		})
	}
}

func TestSchedulerProducer_RecoveryIsolation(t *testing.T) {
	for _, kind := range []string{"live_worker", "other_root", "other_namespace"} {
		t.Run(kind, func(t *testing.T) {
			f, _, _, lease, selected := schedulerAcceptedWorker(t)
			before, err := f.store.GetTask(t.Context(), lease.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			p := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, RunID: lease.Run.RunID, Limit: 1}
			if kind == "other_root" {
				p.RepoRoot = t.TempDir()
			}
			if kind == "other_namespace" {
				p.ProviderNamespace = "foreign-authority"
			}
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			raw, err = schedulerProjectionRegistry(t, producerSecondConnection(t, f)).HandleRequest(t.Context(), "scope-isolation", "daemon", daemonproto.MethodSchedulerDispatchReconcile, raw)
			if kind == "other_namespace" {
				if err == nil {
					t.Fatal("foreign namespace passed authority check")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				got, e := daemonproto.DecodeSchedulerDispatchReconcileResult(raw)
				if e != nil {
					t.Fatal(e)
				}
				if kind == "other_root" && len(got.Observations) != 0 {
					t.Fatalf("foreign root saw local occurrence: %+v", got)
				}
				if kind == "live_worker" && (len(got.Observations) != 1 || got.Observations[0].Identity.State != "leased" || got.Observations[0].Outcome != "") {
					t.Fatalf("live grant became released/terminal: %+v", got)
				}
			}
			after, e := f.store.GetTask(t.Context(), lease.TaskID)
			if e != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("foreign/live recovery changed task: before=%+v after=%+v error=%v", before, after, e)
			}
		})
	}
}

func TestSchedulerProducer_AuditedSelectionRelease(t *testing.T) {
	for _, kind := range []string{"nack", "expired_selection", "transfer"} {
		t.Run(kind, func(t *testing.T) {
			for _, audit := range []string{"status", "work"} {
				t.Run(audit, func(t *testing.T) {
					var f *redispatchFixture
					var selected daemonproto.SchedulerLeaseResult
					var transfer daemonproto.SchedulerDispatchTransferParams
					if kind == "transfer" {
						f, _, transfer = schedulerTransferFixture(t)
					} else {
						f, _, selected = schedulerServiceFixture(t, nil)
					}
					task := transfer.Source.TaskID
					if kind != "transfer" {
						task = selected.Grant.Item.Key
					}
					table := "task_status_log"
					when := "NEW.to_status='todo'"
					if audit == "work" {
						table = "work_logs"
						when = "NEW.event_type='release'"
					}
					if _, err := f.store.DB().Exec("CREATE TRIGGER refuse_selection_audit BEFORE INSERT ON " + table + " WHEN " + when + " BEGIN SELECT RAISE(ABORT,'selection audit refused'); END"); err != nil {
						t.Fatal(err)
					}
					var err error
					switch kind {
					case "nack":
						raw, e := json.Marshal(daemonproto.SchedulerNackParams{Version: 1, Acquisition: selected.Grant.Acquisition, Reason: "selection release audit"})
						if e != nil {
							t.Fatal(e)
						}
						_, err = f.backend.handleNack(t.Context(), raw)
					case "expired_selection":
						if _, e := f.store.DB().Exec("UPDATE dispatch_lifecycle_handles SET expires_at=? WHERE authority_kind='task_execution' AND task_id=?", timefmt.Format(time.Now().UTC().Add(-time.Minute)), task); e != nil {
							t.Fatal(e)
						}
						_, err = schedulerPolicyReconcile(t, f, selected, "")
					case "transfer":
						raw, e := json.Marshal(transfer)
						if e != nil {
							t.Fatal(e)
						}
						_, err = schedulerProjectionRegistry(t, f).HandleRequest(t.Context(), "audit-transfer", "daemon", daemonproto.MethodSchedulerDispatchTransfer, raw)
					}
					if err == nil {
						t.Fatalf("%s discarded mandatory %s audit refusal", kind, audit)
					}
					f.assertLifecycle(t, task, "claimed", "daemon")
					var receipts int
					if e := f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='scheduler_transfer'").Scan(&receipts); e != nil || receipts != 0 {
						t.Fatalf("audit refusal left transfer: %d %v", receipts, e)
					}
				})
			}
		})
	}
}
