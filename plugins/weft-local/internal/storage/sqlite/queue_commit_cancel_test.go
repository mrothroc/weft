package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// SetRenewalCommitHookForTest scopes the scheduling hook to one test database.
func SetRenewalCommitHookForTest(t *testing.T, db *sql.DB, before func(context.Context)) {
	t.Helper()
	hook := func(ctx context.Context, actual *sql.DB) {
		if actual == db {
			before(ctx)
		}
	}
	if !renewalCommitHook.CompareAndSwap(nil, &hook) {
		t.Fatal("renewal commit hook already installed")
	}
	t.Cleanup(func() { renewalCommitHook.Store(nil) })
}

func TestRenewalCommitAfterCancellation(t *testing.T) {
	leaser, grant, _ := tracedRenewalGrant(t)
	before := readLeaseClockRow(t, &SQLiteStore{db: leaser.db}, grant.Run.Lease)
	ctx, cancel := context.WithCancel(renewalGrantContext(t.Context(), grant))
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	SetRenewalCommitHookForTest(t, leaser.db, func(context.Context) { close(entered); <-release })
	done := make(chan error, 1)
	go func() { _, err := leaser.RenewLease(ctx, grant.Run.Lease); done <- err }()
	<-entered
	cancel()
	// Reusing the sole connection proves the cancellation rollback finished.
	conn, err := leaser.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	close(release)
	err = <-done
	var coded interface{ Code() int }
	t.Logf("sql.ErrTxDone=%t SQLite_code_present=%t context_canceled=%t", errors.Is(err, sql.ErrTxDone), errors.As(err, &coded), errors.Is(err, context.Canceled))
	if !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("wrong interleaving: %v", err)
	}
	if after := readLeaseClockRow(t, &SQLiteStore{db: leaser.db}, grant.Run.Lease); before != after {
		t.Fatal("canceled transaction persisted renewal")
	}
	if errors.Is(err, executor.ErrLeaseLost) || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled renewal commit became definite authority loss: %v", err)
	}
}

type renewalCommitFault struct{}

func (renewalCommitFault) Error() string { return "commit storage fault" }
func (renewalCommitFault) Code() int     { return 11 }

func TestRenewalCommitFailureControls(t *testing.T) {
	for _, scenario := range []string{"live_tx_done", "canceled_other", "storage_fault", "canceled_storage_fault"} {
		t.Run(scenario, func(t *testing.T) {
			leaser, grant, trace := tracedRenewalGrant(t)
			ctx, cancel := context.WithCancel(renewalGrantContext(t.Context(), grant))
			defer cancel()
			var fault error = renewalCommitFault{}
			switch scenario {
			case "live_tx_done":
				fault = sql.ErrTxDone
			case "canceled_other":
				fault = errors.New("other commit failure")
			}
			injected := false
			trace.Reset(func(_ context.Context, query string) error {
				if RenewalStatementKind(query) != "commit" {
					return nil
				}
				injected = true
				if scenario == "canceled_other" || scenario == "canceled_storage_fault" {
					cancel()
				}
				return fault
			})
			ack, err := leaser.RenewLease(ctx, grant.Run.Lease)
			var loss *executor.LeaseLostError
			var transient *executor.RenewalTransientError
			if !injected || !errors.Is(err, fault) || !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossRenewalUnavailable || errors.As(err, &transient) || errors.Is(err, context.Canceled) || ack.Lease.Token != "" {
				t.Fatalf("independent commit failure changed: injected=%t ack=%+v err=%v", injected, ack, err)
			}
		})
	}
}

func TestLeaseMutationCommitAfterCancellation(t *testing.T) {
	store, leaser, grant, _, _, _ := leaseClockFixture(t)
	ctx, cancel := context.WithCancel(renewalGrantContext(t.Context(), grant))
	defer cancel()
	err := leaser.WithLeaseMutation(ctx, store, false, func(context.Context, storage.Store) error {
		cancel()
		conn, err := store.DB().Conn(t.Context())
		if err != nil {
			return err
		}
		return conn.Close()
	})
	if !errors.Is(err, sql.ErrTxDone) || !errors.Is(err, context.Canceled) {
		t.Fatalf("mutation commit lost cancellation cause: %v", err)
	}
}
