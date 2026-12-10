package quest

import (
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/sqliteguard/sqliteguardtest"
)

// The quest store keeps busy_timeout and foreign_keys on a pooled connection
// that database/sql replaces; both were set once with db.Exec before.
func TestQuestStoreReplacementConnectionKeepsPragmas(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), ".weft", "quest.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	want := map[string]int{"busy_timeout": 5000, "foreign_keys": 1}
	sqliteguardtest.RequirePragmas(t, store.db, want)
	sqliteguardtest.ReplacePooledConnection(t, store.db)
	sqliteguardtest.RequirePragmas(t, store.db, want)
}
