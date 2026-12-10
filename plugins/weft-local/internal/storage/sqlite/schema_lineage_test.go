package sqlite

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// makeForeignTaskStatusLog rebuilds task_status_log into the OLD MONOLITH shape
// (old_status/new_status columns instead of from_status/to_status), simulating a
// database created by an older/incompatible weft lineage that happens to stamp
// _weft_meta.schema_version equal to the current plugin SchemaVersion (a value
// collision). The reopen path must reject this with a clear actionable error
// instead of a raw "SQL logic error: table task_status_log has no column named
// from_status" thrown deep inside the lifecycle repair audit.
func makeForeignTaskStatusLog(t *testing.T, s *SQLiteStore) {
	t.Helper()
	if _, err := s.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("disabling FK: %v", err)
	}
	if _, err := s.db.Exec(`DROP TABLE task_status_log`); err != nil {
		t.Fatalf("dropping task_status_log: %v", err)
	}
	// Old-monolith shape: old_status/new_status, no from_status/to_status.
	if _, err := s.db.Exec(`CREATE TABLE task_status_log (
		id          TEXT PRIMARY KEY,
		task_id     TEXT NOT NULL,
		old_status  TEXT NOT NULL,
		new_status  TEXT NOT NULL,
		changed_by  TEXT NOT NULL,
		changed_at  TEXT NOT NULL,
		reason      TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		t.Fatalf("creating foreign task_status_log: %v", err)
	}
}

// TestForeignDatabase_RejectedWithClearError pins Bug B: an existing DB whose
// schema_version collides with the current SchemaVersion but whose
// task_status_log carries the old-monolith column shape must be rejected on
// reopen with a typed IncompatibleDatabaseError that names the DB path and is
// actionable — never the raw SQLite "no column named from_status" error.
func TestForeignDatabase_RejectedWithClearError(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "foreign.db")

	// Create a current, healthy DB (schema_version == SchemaVersion).
	s1, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() (initial) error: %v", err)
	}
	makeForeignTaskStatusLog(t, s1)
	if err := s1.Close(); err != nil {
		t.Fatalf("closing initial store: %v", err)
	}

	// Reopen: must fail with the clear incompatible-DB error.
	_, err = New(dbPath, tmpDir, false)
	if err == nil {
		t.Fatal("New() reopened a foreign DB without error; want IncompatibleDatabaseError")
	}

	var incompat *IncompatibleDatabaseError
	if !errors.As(err, &incompat) {
		t.Fatalf("error is not *IncompatibleDatabaseError: %v", err)
	}

	msg := err.Error()
	if !strings.Contains(msg, dbPath) {
		t.Errorf("error message does not name the DB path %q: %s", dbPath, msg)
	}
	// Actionable guidance: move aside / reimport.
	if !strings.Contains(msg, "older") && !strings.Contains(msg, "incompatible") {
		t.Errorf("error message is not actionable (no older/incompatible mention): %s", msg)
	}
	if strings.Contains(msg, "SQL logic error") {
		t.Errorf("error leaked a raw SQLite error instead of a clear message: %s", msg)
	}
	// The specific raw failure this fix prevents: a SQLite insert error naming
	// the missing column. Mentioning from_status as part of an actionable
	// "missing columns" diagnostic is fine; the raw insert error is not.
	if strings.Contains(msg, "has no column named from_status") {
		t.Errorf("error leaked the raw column-insert error instead of a clear message: %s", msg)
	}
}

// TestHealthyDatabase_NotMistakenForForeign guards against a lineage-check
// false positive: a normal current-shape DB must reopen cleanly.
func TestHealthyDatabase_NotMistakenForForeign(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "healthy.db")

	s1, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() (initial) error: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("closing initial store: %v", err)
	}

	s2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() reopened a healthy DB with error: %v", err)
	}
	_ = s2.Close()
}
