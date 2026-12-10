package weftlocal

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestCostAggregatorContextParity(t *testing.T) {
	for _, contextualFirst := range []bool{false, true} {
		root := t.TempDir()
		path := initializeLazyStoreRoot(t, root)
		seed, err := sqlite.New(path, root, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := seed.Close(); err != nil {
			t.Fatal(err)
		}
		p, err := New(path, WithProjectRoot(root))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Close() })
		cap := p.DaemonCapabilities()
		a, b := cap.NewCostAggregator, func() (*sqlite.CostAggregator, error) {
			return cap.NewCostAggregatorContext(sqliteguard.OwnerReadContext(t.Context()))
		}
		if contextualFirst {
			a, b = b, a
		}
		first, err := a()
		if err != nil {
			t.Fatal(err)
		}
		second, err := b()
		if err != nil {
			t.Fatal(err)
		}
		x, xerr := first.AggregateTotal(t.Context(), time.Time{})
		y, yerr := second.AggregateTotal(t.Context(), time.Time{})
		legacy, lerr := p.sqliteDB()
		ctxDB, cerr := p.sqliteDBContext(t.Context())
		if xerr != nil || yerr != nil || !reflect.DeepEqual(x, y) || lerr != nil || cerr != nil || legacy == nil || legacy != ctxDB {
			t.Fatalf("cost/open parity: %v %v, aggregates=%v/%v, handles=%v/%v", xerr, yerr, x, y, lerr, cerr)
		}
	}
	plain := &Plugin{store: struct{ storage.Store }{}}
	if _, before := plain.DaemonCapabilities().NewCostAggregator(); before == nil {
		t.Fatal("legacy opener accepted a store without a handle")
	} else if _, after := plain.DaemonCapabilities().NewCostAggregatorContext(t.Context()); after == nil || after.Error() != before.Error() {
		t.Fatalf("missing-handle refusal changed: %v vs %v", before, after)
	}
	sentinel := errors.New("legacy accessor refused")
	failed := &Plugin{store: parityLegacySQLiteStore{err: sentinel}}
	if _, err := failed.DaemonCapabilities().NewCostAggregatorContext(t.Context()); !errors.Is(err, sentinel) {
		t.Fatalf("contextual open lost the legacy accessor error: %v", err)
	}
	contextualErr := errors.New("context accessor refused")
	ctx := sqliteguard.OwnerReadContext(t.Context())
	both := &Plugin{store: parityContextSQLiteStore{
		parityLegacySQLiteStore: parityLegacySQLiteStore{err: sentinel},
		contextOpen: func(got context.Context) (*sql.DB, error) {
			if got != ctx {
				t.Fatal("contextual accessor did not receive the request context")
			}
			return nil, contextualErr
		},
	}}
	if _, err := both.DaemonCapabilities().NewCostAggregator(); !errors.Is(err, sentinel) {
		t.Fatalf("legacy cost open changed accessor: %v", err)
	}
	if _, err := both.DaemonCapabilities().NewCostAggregatorContext(ctx); !errors.Is(err, contextualErr) {
		t.Fatalf("contextual cost open changed accessor: %v", err)
	}
	root := t.TempDir()
	s, err := sqlite.New(filepath.Join(root, "legacy.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	legacyOnly := &Plugin{store: parityLegacySQLiteStore{db: s.DB()}}
	if got, err := legacyOnly.sqliteDBContext(t.Context()); err != nil || got != s.DB() {
		t.Fatalf("contextual resolver failed to reuse legacy handle: got=%p err=%v", got, err)
	}
}

type parityLegacySQLiteStore struct {
	storage.Store
	db  *sql.DB
	err error
}

func (s parityLegacySQLiteStore) SQLiteDB() (*sql.DB, error) { return s.db, s.err }

type parityContextSQLiteStore struct {
	parityLegacySQLiteStore
	contextOpen func(context.Context) (*sql.DB, error)
}

func (s parityContextSQLiteStore) SQLiteDBContext(ctx context.Context) (*sql.DB, error) {
	return s.contextOpen(ctx)
}
