package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestFailedCommitDiscardsConnection(t *testing.T) {
	for _, name := range []string{"WithTx", "QueueAcquisition", "EnsureEntity"} {
		t.Run(name, func(t *testing.T) {
			store, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
			ctx := t.Context()
			injected := errors.New("injected COMMIT failure before SQLite ends the transaction")
			trace.Reset(func(_ context.Context, statement string) error {
				if statement == "commit" {
					return leaveTransactionOpenError{injected}
				}
				return nil
			})

			var transact func() error
			switch name {
			case "WithTx":
				transact = func() error {
					return store.WithTx(ctx, func(storage.Store) error { return nil })
				}
			case "QueueAcquisition":
				leaser := NewSQLiteTaskLeaser(store.DB(), "worker", nil)
				transact = func() error {
					return leaser.withAcquisitionTx(ctx, nil, func(tx *sql.Tx, _ storage.Store) error {
						return reserveLeaseWriter(ctx, tx)
					})
				}
			case "EnsureEntity":
				entities := NewEntityStore(store.DB(), nil)
				transact = func() error { return entities.EnsureEntity(ctx, "test_entity", nil) }
			}
			if err := transact(); !errors.Is(err, injected) {
				t.Fatalf("first transaction = %v, want injected COMMIT failure", err)
			}
			trace.Reset(nil)
			if err := transact(); err != nil {
				t.Fatalf("next transaction on the same store: %v", err)
			}
		})
	}
}
