package storeinit

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestOpenSQLiteContextParity(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, open := range []func(string, string) (storage.Store, error){
		func(path, root string) (storage.Store, error) { return OpenSQLite(path, root, false) },
		func(path, root string) (storage.Store, error) { return OpenSQLiteContext(ctx, path, root, false) },
	} {
		root := t.TempDir()
		path := filepath.Join(root, "store.db")
		store, err := open(path, root)
		if err != nil {
			t.Fatal(err)
		}
		db := store.(interface{ DB() *sql.DB }).DB()
		var mode string
		if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
			t.Fatalf("journal mode=%q err=%v", mode, err)
		}
		var ledger int
		if err := db.QueryRow("SELECT count(*) FROM _weft_plugin_weft_local_migrations").Scan(&ledger); err != nil || ledger == 0 {
			t.Fatalf("cohabitation ledger=%d: %v", ledger, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		bad := filepath.Join(root, "bad.db")
		if err := os.WriteFile(bad, []byte("foreign file"), 0600); err != nil {
			t.Fatal(err)
		}
		if store, err := open(bad, root); store != nil || err == nil {
			t.Fatalf("foreign file accepted: %v, %v", store, err)
		}
		if store, err := OpenSQLiteContext(ctx, filepath.Join(root, "absent.db"), root, false, sqlite.WithDecisionMigrationAccess()); store != nil || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("maintenance open = %v, %v", store, err)
		}
	}
}
