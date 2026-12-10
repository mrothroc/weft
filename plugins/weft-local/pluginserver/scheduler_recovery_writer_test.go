package pluginserver

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestSchedulerProducer_RecoveryWriterOrderings(t *testing.T) {
	// AC 9 legacy control: only an undeclared grant may be restored by
	// expiry. Declared unknown grants are covered by the retained-hold tests.

	for _, operation := range []string{"renewal", "terminal", "cancel"} {
		for _, expiryFirst := range []bool{false, true} {
			order := "operation_first"
			if expiryFirst {
				order = "expiry_first"
			}
			t.Run(operation+"/"+order, func(t *testing.T) {
				f, r, b, lease, selected := schedulerAcceptedWorker(t, false)
				cold := producerSecondConnection(t, f)
				projection, e := schedulerPolicyReconcile(t, f, selected, lease.Run.RunID)
				if e != nil {
					t.Fatal(e)
				}
				observation := projection.Observations[0]
				cancel := daemonproto.SchedulerDispatchCancelParams{Version: 1, Origin: observation.Transfer.Origin, Target: &daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: observation.Lifecycle.Binding, Handle: observation.Lifecycle.Handle, ExpectedProviderNamespace: selected.ProviderNamespace}, EffectID: "writer-cancel"}
				cancel.CommandDigest, e = daemonproto.SchedulerDispatchCancelDigest(cancel)
				if e != nil {
					t.Fatal(e)
				}
				cancelRaw, e := json.Marshal(cancel)
				if e != nil {
					t.Fatal(e)
				}
				binding := daemonproto.WorkerExecutionBinding{Run: &lease.Run, ExecutionID: lease.ExecutionID, Lease: &executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}}
				renewalRaw, e := json.Marshal(binding)
				if e != nil {
					t.Fatal(e)
				}
				terminalRaw, e := json.Marshal(daemonproto.WorkerCompleteParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken})
				if e != nil {
					t.Fatal(e)
				}
				if operation == "terminal" {
					enterSchedulerWorkerCheckedWork(t, b, lease)
				}
				var expiryText string
				if e = f.store.DB().QueryRow("SELECT lease_expires_at FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&expiryText); e != nil {
					t.Fatal(e)
				}
				expiry, e := timefmt.Parse(expiryText)
				if e != nil {
					t.Fatal(e)
				}
				// Renewal before the old deadline extends beyond the recovery sample.
				if e = b.snapshotBinding().leaser.ConfigureLeaseClock(time.Hour, func() time.Time { return expiry.Add(-time.Second) }); e != nil {
					t.Fatal(e)
				}
				ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
				defer stop()
				operate := func() error {
					switch operation {
					case "renewal":
						_, e := b.handleRenew(ctx, renewalRaw)
						return e
					case "terminal":
						_, e := b.handleComplete(ctx, terminalRaw)
						return e
					default:
						_, e := r.HandleRequest(ctx, "writer-cancel", "daemon", daemonproto.MethodSchedulerDispatchCancel, cancelRaw)
						return e
					}
				}
				p := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, RunID: lease.Run.RunID, Limit: 1}
				recovered := make(chan error, 1)
				entered, release := make(chan struct{}), make(chan struct{})
				var once sync.Once
				clock := func() time.Time {
					once.Do(func() { close(entered); <-release })
					return expiry.Add(time.Second)
				}
				recoverRun := func() {
					_, e := cold.store.ReconcileSchedulerDispatch(ctx, p, clock, func(releaseCtx context.Context, tx storage.Store, task, actor string) error {
						_, e := f.backend.taskSvc.InTransaction(tx).ReleaseAudited(releaseCtx, task, actor, "scheduler worker lease expired")
						return e
					})
					recovered <- e
				}
				var operationErr error
				if expiryFirst {
					go recoverRun()
					select {
					case <-entered:
					case <-ctx.Done():
						t.Fatal("recovery writer barrier not reached")
					}
					operationDone := make(chan error, 1)
					started := make(chan struct{})
					go func() { close(started); operationDone <- operate() }()
					<-started
					close(release)
					if e = <-recovered; e != nil {
						t.Fatal(e)
					}
					operationErr = <-operationDone
				} else {
					operationErr = operate()
					close(release)
					recoverRun()
					if e = <-recovered; e != nil {
						t.Fatal(e)
					}
				}
				if expiryFirst && operation != "cancel" {
					if operationErr == nil {
						t.Fatal("expired old grant retained writer authority")
					}
				} else if operationErr != nil {
					t.Fatalf("winning operation refused: %v", operationErr)
				}
				var status, generation string
				if e = f.store.DB().QueryRow("SELECT status,CAST(lease_generation AS TEXT) FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&status, &generation); e != nil {
					t.Fatal(e)
				}
				want := "leased"
				outcome := ""
				if expiryFirst {
					want = "pending"
				}
				if operation == "cancel" {
					want = "failed"
					outcome = "cancel"
				}
				if operation == "terminal" && !expiryFirst {
					want = "completed"
					outcome = "complete"
				}
				if status != want {
					t.Fatalf("writer winner overwritten: status=%s want=%s generation=%s", status, want, generation)
				}
				after, e := schedulerPolicyReconcile(t, f, selected, lease.Run.RunID)
				if e != nil {
					t.Fatal(e)
				}
				if len(after.Observations) != 1 || after.Observations[0].Outcome != outcome {
					t.Fatalf("contradictory feedback after writer race: %+v", after)
				}
				if expiryFirst && generation == lease.LeaseGeneration {
					t.Fatal("expiry did not fence old generation")
				}
			})
		}
	}
}
