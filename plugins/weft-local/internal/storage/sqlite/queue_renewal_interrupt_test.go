package sqlite

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/executor"
)

type renewalInterruptFault int

func (f renewalInterruptFault) Error() string { return "controlled SQLite driver failure" }
func (f renewalInterruptFault) Code() int     { return int(f) }

func TestRenewalBeginInterruptClassification(t *testing.T) {
	for _, tc := range []struct {
		name      string
		code      int
		cancel    bool
		transient bool
	}{{"canceled_interrupt", 9, true, true}, {"live_interrupt", 9, false, false}, {"canceled_corruption", 11, true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			leaser, grant, trace := tracedRenewalGrant(t)
			live := renewalGrantContext(t.Context(), grant)
			ctx, cancel := context.WithCancel(live)
			defer cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			fault := renewalInterruptFault(tc.code)
			trace.Reset(func(_ context.Context, query string) error {
				if RenewalStatementKind(query) == "begin" {
					close(entered)
					<-release
					return fault
				}
				return nil
			})
			done := make(chan error, 1)
			go func() {
				ack, err := leaser.RenewLease(ctx, grant.Run.Lease)
				if ack.Lease.Token != "" {
					t.Errorf("failed BEGIN manufactured renewal authority: %+v", ack)
				}
				done <- err
			}()
			<-entered
			if tc.cancel {
				cancel()
			}
			close(release)
			err := <-done
			if !errors.Is(err, fault) {
				t.Fatalf("lost original typed driver cause: %T %v", err, err)
			}
			var attempt *executor.RenewalTransientError
			if tc.transient {
				if !errors.As(err, &attempt) || attempt.Category != "context_canceled" || attempt.Phase != "renewal_update" || !errors.Is(err, context.Canceled) || errors.Is(err, executor.ErrLeaseLost) {
					t.Fatalf("canceled interrupted BEGIN revoked confirmed authority: %T %v", err, err)
				}
				if attempt.Binding.Lease != grant.Run.Lease || attempt.Binding.Run.RunID != grant.Run.RunID {
					t.Fatalf("cancellation changed binding: %+v", attempt.Binding)
				}
			} else {
				var loss *executor.LeaseLostError
				if !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossRenewalUnavailable || errors.As(err, &attempt) {
					t.Fatalf("genuine storage failure no longer fails closed: %T %v", err, err)
				}
			}
			if got := trace.Statements(); !reflect.DeepEqual(got, []string{"begin"}) {
				t.Fatalf("BEGIN fault reached extra SQL effects: %v", got)
			}
			trace.Reset(nil)
			reason, checkErr := leaser.CheckLeaseRef(live, grant.Run.Lease)
			if checkErr != nil || reason != "" {
				t.Fatalf("failed attempt changed live grant: reason=%s err=%v", reason, checkErr)
			}
		})
	}
}
