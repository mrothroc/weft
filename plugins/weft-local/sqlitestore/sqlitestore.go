// Package sqlitestore is the public proxy for plugins/weft-local/internal/storage/sqlite.
// It exists so external packages (notably internal/cli and the host e2e/
// integration test suites) can construct the plugin SQLiteStore without
// violating Go's internal/ visibility rule.
//
// Added to support daemon + sync wiring after the embeddedstorage cutover left
// host internal/storage/sqlite with a stale SchemaVersion.
//
// The proxy deliberately re-exports only the production surface. Test-only
// bypasses (raw SQL exec, forced-status planting) are NOT promoted here: they
// live in the plugin-internal sqlitetest package so they never reach a host
// binary. The SQLiteStore alias is a transparent alias of the production type;
// since that type no longer carries *ForTest methods (storage-containment
// work), the alias cannot re-promote them. Host test code that needs raw SQL
// uses the production DB() accessor directly.
package sqlitestore

import (
	"context"
	"database/sql"
	"fmt"

	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

// SQLiteStore aliases the plugin SQLiteStore so callers in internal/cli can
// reference it as sqlitestore.SQLiteStore.
type SQLiteStore = pluginsqlite.SQLiteStore

// SQLiteTaskLeaser aliases the plugin SQLiteTaskLeaser.
type SQLiteTaskLeaser = pluginsqlite.SQLiteTaskLeaser

// New opens a plugin SQLiteStore through the shared initializer after checking
// that the selected path is eligible for a guarded open.
func New(dbPath, projectRoot string, exportEnabled bool) (*SQLiteStore, error) {
	ctx := context.Background()
	return storeinit.GuardSelectedStoreOpen(ctx, dbPath, projectRoot, func(path string, options ...pluginsqlite.OpenOption) (*SQLiteStore, error) {
		return openSQLite(ctx, path, projectRoot, exportEnabled, options...)
	})
}

// NewForWrite opens the selected store for an intentional write or
// initialization, including when the selected path does not exist yet.
func NewForWrite(ctx context.Context, dbPath, projectRoot string, exportEnabled bool) (*SQLiteStore, error) {
	return openSQLite(ctx, dbPath, projectRoot, exportEnabled)
}

func openSQLite(ctx context.Context, dbPath, projectRoot string, exportEnabled bool, options ...pluginsqlite.OpenOption) (*SQLiteStore, error) {
	store, err := storeinit.OpenSQLiteContext(ctx, dbPath, projectRoot, exportEnabled, options...)
	if err != nil {
		return nil, err
	}
	sqliteStore, ok := store.(*SQLiteStore)
	if !ok {
		_ = store.Close()
		return nil, fmt.Errorf("SQLite initializer returned unexpected store type %T", store)
	}
	return sqliteStore, nil
}

// NewSQLiteTaskLeaser constructs a leaser. See pluginsqlite.NewSQLiteTaskLeaser.
func NewSQLiteTaskLeaser(db *sql.DB, workerID string, engines []string) *SQLiteTaskLeaser {
	return pluginsqlite.NewSQLiteTaskLeaser(db, workerID, engines)
}
