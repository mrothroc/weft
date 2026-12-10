package sqlite

import (
	"context"
	"errors"
	"fmt"

	nativeSQLite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// txKind is how a transaction relates to the database writer.
type txKind int

const (
	// txWrite holds the writer before the callback runs.
	txWrite txKind = iota
	// txRead is one snapshot in which SQLite refuses every write.
	txRead
	// txOptimistic reads a snapshot first and may write later; a concurrent
	// commit surfaces as a conflict.
	txOptimistic
)

var _ storage.SnapshotTxStore = (*SQLiteStore)(nil)

// WithReadTx executes fn within one read-only snapshot.
func (s *SQLiteStore) WithReadTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.withTx(ctx, txRead, fn)
}

// WithOptimisticTx executes fn within a deferred transaction that takes the
// writer only at its first write.
func (s *SQLiteStore) WithOptimisticTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.withTx(ctx, txOptimistic, fn)
}

func (k txKind) prepare(ctx context.Context, tx *storeTx, txs *txStore) error {
	switch k {
	case txWrite:
		if err := txs.reserveWriter(ctx); err != nil {
			return fmt.Errorf("reserving the transaction writer: %w", err)
		}
	case txRead:
		if err := tx.refuseWrites(ctx); err != nil {
			return fmt.Errorf("opening read-only transaction: %w", err)
		}
	}
	return nil
}

// explain names the transaction kind when SQLite refused a write inside a
// read-only transaction, so a misclassified call site says what to change.
func (k txKind) explain(err error) error {
	var native *nativeSQLite.Error
	if k != txRead || !errors.As(err, &native) || native.Code()&0xff != sqlite3.SQLITE_READONLY {
		return err
	}
	return fmt.Errorf("write attempted inside a read-only transaction (storage.ReadTx); use WithTx for a transaction that writes: %w: %w", model.ErrInvalid, err)
}

// reserveWriter obtains the database-wide writer before the first read.
// The zero-row UPDATE takes it even when there are no tasks.
func (t *txStore) reserveWriter(ctx context.Context) error {
	if t.writerReserved {
		return nil
	}
	if _, err := t.tx.ExecContext(ctx, "UPDATE tasks SET id=id WHERE 0"); err != nil {
		return err
	}
	t.writerReserved = true
	return nil
}

// ownTx is the store's own deferred transaction. Each caller inside this
// package orders its statements itself (most write first, and their tests pin
// the statement that takes the writer). Code outside the package cannot reach
// it: it gets WithTx, storage.ReadTx or storage.OptimisticTx.
func (s *SQLiteStore) ownTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.withTx(ctx, txOptimistic, fn)
}

func (s *DecisionContextStore) ownTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.SQLiteStore.ownTx(ctx, func(store storage.Store) error { store.(*txStore).decisionMode = true; return fn(store) })
}

// ownTxMark asks WithTx for the store's own deferred form. The key is
// unexported, so only this package can set it; it travels through a wrapper
// that forwards the context, which a type assertion would not.
type ownTxMark struct{}

// ownTxOn opens the store's own deferred transaction on a store handed in
// through the storage port, possibly wrapped. A store from another provider
// ignores the mark and keeps the transaction semantics that provider supplies.
func ownTxOn(ctx context.Context, store storage.Store, fn func(storage.Store) error) error {
	return store.WithTx(context.WithValue(ctx, ownTxMark{}, true), fn)
}
