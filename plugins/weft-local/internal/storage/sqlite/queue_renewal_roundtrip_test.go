package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func tracedRenewalGrant(t *testing.T) (*SQLiteTaskLeaser, *QueueLeaseRecord, *RenewalSQLTrace) {
	t.Helper()
	store, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
	leaser := NewSQLiteTaskLeaser(store.DB(), "holder", []string{"codex", "engine"})
	input := runQueueInput()
	if err := leaser.Enqueue(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	grant, err := leaser.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	trace.Reset(nil)
	return leaser, grant, trace
}
func renewalGrantContext(ctx context.Context, grant *QueueLeaseRecord) context.Context {
	return executor.WithLeaseBinding(ctx, executor.LeaseBinding{TaskID: grant.TaskID, Lease: grant.Run.Lease, Run: grant.Run})
}
func TestRenewalSuccessfulStatementCount(t *testing.T) {
	leaser, grant, trace := tracedRenewalGrant(t)
	ack, err := leaser.RenewLease(renewalGrantContext(t.Context(), grant), grant.Run.Lease)
	if err != nil || ack.Lease != grant.Run.Lease {
		t.Fatalf("renewal=%+v err=%v", ack, err)
	}
	statements := trace.Statements()
	expected := []string{"begin", "writer_reservation", "renewal_update", "commit"}
	if len(statements) != len(expected) {
		t.Fatalf("successful renewal needs one serialized transaction and no preflight lookup; statements=%v", statements)
	}
	for i, kind := range expected {
		if got := RenewalStatementKind(statements[i]); got != kind {
			t.Fatalf("statement %d: kind=%s want=%s SQL=%s", i, got, kind, statements[i])
		}
	}
}
func TestRenewalStandaloneLegacyLookupCannotCancelGrant(t *testing.T) {
	for _, operation := range []string{"renew", "check"} {
		t.Run(operation, func(t *testing.T) {
			leaser, grant, trace := tracedRenewalGrant(t)
			ctx, cancel := context.WithCancel(renewalGrantContext(t.Context(), grant))
			defer cancel()
			trace.Reset(func(ctx context.Context, query string) error {
				if RenewalStatementKind(query) == "legacy_lookup" {
					cancel()
					return ctx.Err()
				}
				return nil
			})
			var err error
			if operation == "renew" {
				_, err = leaser.RenewLease(ctx, grant.Run.Lease)
			} else {
				var reason executor.LeaseLossReason
				reason, err = leaser.CheckLeaseRef(ctx, grant.Run.Lease)
				if reason != "" {
					t.Errorf("valid grant check refused: %s", reason)
				}
			}
			if err != nil || ctx.Err() != nil {
				t.Fatalf("unnecessary legacy lookup cancelled valid %s: err=%v ctx=%v", operation, err, ctx.Err())
			}
		})
	}
}
func TestRenewalStorageFailuresPreserveClassification(t *testing.T) {
	for _, kind := range []string{"renewal_update", "authority_read"} {
		for _, cause := range []error{context.DeadlineExceeded, errors.New("database is locked (SQLITE_BUSY)")} {
			t.Run(kind+"/"+cause.Error(), func(t *testing.T) {
				leaser, grant, trace := tracedRenewalGrant(t)
				trace.Reset(func(_ context.Context, query string) error {
					if RenewalStatementKind(query) == kind {
						return cause
					}
					return nil
				})
				ctx := renewalGrantContext(t.Context(), grant)
				var err error
				if kind == "renewal_update" {
					_, err = leaser.RenewLease(ctx, grant.Run.Lease)
				} else {
					var reason executor.LeaseLossReason
					reason, err = leaser.CheckLeaseRef(ctx, grant.Run.Lease)
					if reason != "" {
						t.Errorf("storage error classified as definite loss: %s", reason)
					}
				}
				if !errors.Is(err, cause) {
					t.Fatalf("storage cause lost: %v", err)
				}
				if kind == "renewal_update" {
					var lost *executor.LeaseLostError
					if errors.Is(cause, context.DeadlineExceeded) {
						if !executor.IsRenewalTransient(err, func() executor.LeaseBinding { b, _ := executor.LeaseBindingFromContext(ctx); return b }()) {
							t.Fatalf("deadline did not preserve transient attempt: %v", err)
						}
					} else if !errors.As(err, &lost) || lost.Loss.Reason != executor.LeaseLossRenewalUnavailable {
						t.Fatalf("uncoded string error became retryable: %v", err)
					}
				}
			})
		}
	}
}

func TestRenewalFailedClassificationRemainsTransient(t *testing.T) {
	leaser, grant, trace := tracedRenewalGrant(t)
	now := time.Now().UTC().Add(time.Hour)
	leaser.now = func() time.Time { return now }
	cause := context.DeadlineExceeded
	trace.Reset(func(_ context.Context, query string) error {
		if RenewalStatementKind(query) == "authority_read" {
			return cause
		}
		return nil
	})
	_, err := leaser.RenewLease(renewalGrantContext(t.Context(), grant), grant.Run.Lease)
	binding, _ := executor.LeaseBindingFromContext(renewalGrantContext(t.Context(), grant))
	if !errors.Is(err, cause) || !executor.IsRenewalTransient(err, binding) {
		t.Fatalf("failed classification became definite loss or dropped cause: %v", err)
	}
}
