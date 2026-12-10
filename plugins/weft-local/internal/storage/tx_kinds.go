package storage

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// Store.WithTx is the write transaction: the store holds its writer before
// the callback runs, so a callback that reads and then writes cannot lose to
// a commit that lands in between. The two transactions below are the explicit
// exceptions, and a store that cannot provide them refuses.

// SnapshotTxStore is implemented by stores that can open a transaction
// without taking the writer first.
type SnapshotTxStore interface {
	// WithReadTx gives the callback one consistent snapshot. The store
	// refuses any write made inside it.
	WithReadTx(ctx context.Context, fn func(Store) error) error
	// WithOptimisticTx reads a snapshot first and writes later on purpose.
	// A commit by another writer in between surfaces as a conflict, which
	// the caller must be built to handle.
	WithOptimisticTx(ctx context.Context, fn func(Store) error) error
}

// TxStore is any port that opens the store's write transaction.
type TxStore interface {
	WithTx(ctx context.Context, fn func(Store) error) error
}

// ReadTx runs fn in a read-only snapshot transaction.
func ReadTx(ctx context.Context, store TxStore, fn func(Store) error) error {
	snapshots, ok := store.(SnapshotTxStore)
	if !ok {
		return fmt.Errorf("store %T has no read-only transaction: %w", store, model.ErrServiceUnavailable)
	}
	return snapshots.WithReadTx(ctx, fn)
}

// OptimisticTx runs fn in a snapshot-first transaction that may write. Each
// call site is listed, with its reason, in the sqlite package's transaction
// guard test.
func OptimisticTx(ctx context.Context, store TxStore, fn func(Store) error) error {
	snapshots, ok := store.(SnapshotTxStore)
	if !ok {
		return fmt.Errorf("store %T has no optimistic transaction: %w", store, model.ErrServiceUnavailable)
	}
	return snapshots.WithOptimisticTx(ctx, fn)
}
