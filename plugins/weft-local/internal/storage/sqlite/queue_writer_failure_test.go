package sqlite

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestLeaseWriterTransactionFailuresDoNotPublishSuccess(t *testing.T) {
	for _, path := range leaseClockPaths {
		for _, phase := range []string{"begin", "writer_reservation", "commit"} {
			for _, fault := range []struct {
				name  string
				cause error
			}{
				{"busy", renewalBusyFault{}}, {"cancelled", context.Canceled}, {"deadline", context.DeadlineExceeded},
			} {
				t.Run(path+"/"+phase+"/"+fault.name, func(t *testing.T) {
					store, leaser, grant, trace, foreign, _ := leaseClockFixture(t)
					before := readLeaseClockRow(t, store, grant.Run.Lease)
					injected := false
					trace.Reset(func(_ context.Context, query string) error {
						if RenewalStatementKind(query) == phase {
							injected = true
							return fault.cause
						}
						return nil
					})
					result := runLeaseClockPath(t.Context(), path, store, leaser, grant)
					if !injected || !errors.Is(result.err, fault.cause) {
						t.Fatalf("%s failure not preserved: injected=%t err=%v", phase, injected, result.err)
					}
					if path == "RenewLease" {
						var transient *executor.RenewalTransientError
						binding, _ := executor.LeaseBindingFromContext(renewalGrantContext(t.Context(), grant))
						if !errors.As(result.err, &transient) || transient.Category != RenewalStoreCategory(fault.cause) || !executor.IsRenewalTransient(result.err, binding) || errors.Is(result.err, executor.ErrLeaseLost) {
							t.Errorf("renewal %s failure is not a valid retryable attempt: %v", phase, result.err)
						}
						if result.ack.Lease.Token != "" {
							t.Errorf("failed renewal published acknowledgement: %+v", result.ack)
						}
					}
					if phase != "commit" && result.called {
						t.Error("callback entered before writer reservation")
					}
					if result.notified {
						t.Error("failed transaction published notification")
					}
					trace.Reset(nil)
					if after := readLeaseClockRow(t, store, grant.Run.Lease); after != before {
						t.Errorf("failed transaction persisted write: before=%+v after=%+v", before, after)
					}
					leaser.mu.Lock()
					active := leaser.activeRows[grant.RowID]
					leaser.mu.Unlock()
					if active != grant.LeaseGeneration {
						t.Error("failed transaction deleted local grant")
					}
					if _, err := foreign.ExecContext(t.Context(), "UPDATE task_queue SET id=id WHERE 0"); err != nil {
						t.Fatalf("failed transaction leaked writer: %v", err)
					}
					// The same grant remains usable once the failure injection is gone.
					if retry := runLeaseClockPath(t.Context(), path, store, leaser, grant); retry.err != nil {
						t.Errorf("grant unusable after transient transaction failure: %v", retry.err)
					}
				})
			}
		}
	}
}

func TestLeaseMutationCallbackRollbackKeepsNotificationsBuffered(t *testing.T) {
	store, leaser, grant, _, _, _ := leaseClockFixture(t)
	before := readLeaseClockRow(t, store, grant.Run.Lease)
	cause := errors.New("callback failed")
	notified := false
	ctx := renewalGrantContext(t.Context(), grant)
	err := leaser.WithLeaseMutation(ctx, store, false, func(ctx context.Context, scoped storage.Store) error {
		if !AfterCommit(scoped, func() { notified = true }) {
			t.Error("missing transaction notification buffer")
		}
		if _, err := scoped.(*txStore).tx.ExecContext(ctx, "UPDATE task_queue SET priority=priority+1 WHERE id=?", grant.RowID); err != nil {
			return err
		}
		return cause
	})
	if !errors.Is(err, cause) || errors.Is(err, executor.ErrLeaseLost) {
		t.Errorf("callback error changed: %v", err)
	}
	if notified || readLeaseClockRow(t, store, grant.Run.Lease) != before {
		t.Error("failed callback committed state or notification")
	}
	err = leaser.WithLeaseMutation(ctx, store, false, func(_ context.Context, scoped storage.Store) error {
		if !AfterCommit(scoped, func() { notified = true }) {
			t.Error("missing transaction notification buffer")
		}
		return nil
	})
	if err != nil || !notified {
		t.Errorf("committed callback did not publish notification: notified=%t err=%v", notified, err)
	}
}
