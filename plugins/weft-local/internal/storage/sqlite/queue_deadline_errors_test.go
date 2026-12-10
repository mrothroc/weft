package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

// admissionExpiryContext lets the SQL trace expire a deadline deterministically.
// Its embedded cancellation provides Done; Err models an elapsed deadline.
type admissionExpiryContext struct{ context.Context }

func (c admissionExpiryContext) Err() error {
	if c.Context.Err() != nil {
		return context.DeadlineExceeded
	}
	return nil
}

func TestEnqueueDeadlineCommitErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		name      string
		driverErr error
		timeout   bool
	}{
		{"cancelled-transaction", sql.ErrTxDone, true},
		{"unrelated-driver-failure", errors.New("injected driver failure"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
			l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
			deadline := time.Now().UTC().Add(time.Hour)
			base, expire := context.WithDeadline(t.Context(), deadline)
			defer expire()
			ctx := admissionExpiryContext{base}
			l.now = func() time.Time { return deadline.Add(-time.Nanosecond) }
			trace.Reset(func(_ context.Context, query string) error {
				if query == "commit" {
					expire()
					return tc.driverErr
				}
				return nil
			})
			err := l.Enqueue(ctx, runQueueInput())
			if !errors.Is(err, tc.driverErr) || errors.Is(err, context.DeadlineExceeded) != tc.timeout {
				t.Fatalf("commit error=%v want cause=%v timeout=%t", err, tc.driverErr, tc.timeout)
			}
			requireAdmissionRows(t, s.DB(), 0)
		})
	}
}
