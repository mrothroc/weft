package weftlocal

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"wefthq.dev/weft/internal/sqliteguard"
)

func TestLazyStoreSQLiteDBContextParity(t *testing.T) {
	ctx, cancel := context.WithCancel(sqliteguard.OwnerReadContext(t.Context()))
	cancel()
	for _, contextualFirst := range []bool{false, true} {
		root := t.TempDir()
		store := newLazyStore(initializeLazyStoreRoot(t, root), root, false)
		t.Cleanup(func() { _ = store.Close() })
		a, b := store.SQLiteDB, func() (*sql.DB, error) { return store.SQLiteDBContext(ctx) }
		if contextualFirst {
			a, b = b, a
		}
		first, err := a()
		second, next := b()
		if err != nil || next != nil || first == nil || second != first || store.WorkflowProjectRoot() != root {
			t.Fatalf("lazy open parity: first=%p second=%p open=%v again=%v", first, second, err, next)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := b(); !errors.Is(err, errStoreClosed) {
			t.Fatalf("closed lazy store resolved: %v", err)
		}
	}
}
