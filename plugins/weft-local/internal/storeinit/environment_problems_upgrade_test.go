package storeinit

import (
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestEnvironmentProblemsUpgrade(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	store, err := OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	// v85 is purely additive. Remove its task triggers and table (including
	// the table's index and maintenance fences) to recreate the preceding store.
	db := store.(*sqlite.SQLiteStore).DB()
	if _, err = db.Exec(`DROP TRIGGER environment_problems_close;
 DROP TRIGGER environment_problems_delete;
 DROP TABLE run_environment_problems;
 UPDATE _weft_meta SET value='84' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		store, err = OpenSQLite(path, root, false)
		if err != nil {
			t.Fatal(err)
		}
		var version, count int
		err = store.(*sqlite.SQLiteStore).DB().QueryRow("SELECT value,(SELECT count(*) FROM run_environment_problems) FROM _weft_meta WHERE key='schema_version'").Scan(&version, &count)
		if err != nil || version != sqlite.SchemaVersion || count != 0 {
			t.Fatal(version, count, err)
		}
		if err = store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
