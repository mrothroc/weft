package storeinit

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestContinuationProductionUpgrade(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "legacy.db")
	ddl, err := os.ReadFile("../storage/sqlite/testdata/schema_v70.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		store, err := OpenSQLite(path, root, false)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		err = store.(*sqlite.SQLiteStore).DB().QueryRow("SELECT count(*) FROM run_continuations").Scan(&n)
		if err != nil || n != 0 {
			t.Fatal(n, err)
		}
		if err = store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
