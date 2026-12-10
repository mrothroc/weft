package sqlite

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// Remove later-version additions when a test deliberately rewinds a fresh store.
// Real historical fixtures never contained these tables or the cutover marker.
func removeAttestationCutoverForHistoricalFixture(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, query := range []string{
		`DROP TABLE IF EXISTS design_operator_overrides`,
		`DROP TABLE IF EXISTS design_review_attestations`,
		`DROP TABLE IF EXISTS design_approval_grandfathers`,
		`DELETE FROM _weft_meta WHERE key='design_attestation_cutover_v58'`,
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
}

// newTestStore creates a fresh SQLiteStore backed by a temporary database.
func newTestStore(t *testing.T) *SQLiteStore {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New(%q): %v", dbPath, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
