package sqlite

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
)

type renewalBusyFault struct{}

func (renewalBusyFault) Error() string { return "test driver busy" }
func (renewalBusyFault) Code() int     { return 5 }

func TestRenewalUpdateTransientFailureIsNotLeaseLoss(t *testing.T) {
	for _, fault := range []struct {
		name  string
		cause error
	}{{"deadline", context.DeadlineExceeded}, {"sqlite_busy", renewalBusyFault{}}} {
		t.Run(fault.name, func(t *testing.T) {
			leaser, grant, trace := tracedRenewalGrant(t)
			injected := false
			trace.Reset(func(_ context.Context, query string) error {
				if RenewalStatementKind(query) == "renewal_update" && !injected {
					injected = true
					return fault.cause
				}
				return nil
			})
			ctx := renewalGrantContext(t.Context(), grant)
			_, err := leaser.RenewLease(ctx, grant.Run.Lease)
			if err == nil {
				t.Fatal("injected renewal statement error disappeared")
			}
			if !errors.Is(err, fault.cause) {
				t.Errorf("transient store cause was not preserved: %v", err)
			}
			if errors.Is(err, executor.ErrLeaseLost) {
				t.Errorf("transient renewal UPDATE failure was reported as definite LEASE_LOST: %v", err)
			}
			var category interface{ RenewalTransientCategory() string }
			if !errors.As(err, &category) {
				t.Errorf("transient renewal UPDATE failure lacks neutral attempt classification: %v", err)
			}
			ack, err := leaser.RenewLease(ctx, grant.Run.Lease)
			if err != nil || ack.Lease != grant.Run.Lease {
				t.Fatalf("same live grant did not renew after transient injection: %+v %v", ack, err)
			}
			// Real disappearance, rather than unavailable classification, is definite.
			if _, err := leaser.db.ExecContext(ctx, "DELETE FROM task_queue WHERE id=?", grant.Run.Lease.Token); err != nil {
				t.Fatal(err)
			}
			_, err = leaser.RenewLease(ctx, grant.Run.Lease)
			var loss *executor.LeaseLostError
			if !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossNotFound {
				t.Errorf("authority actually gone did not produce not_found: %v", err)
			}
		})
	}
}
