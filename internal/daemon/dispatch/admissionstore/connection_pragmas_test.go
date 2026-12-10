package admissionstore

import (
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/sqliteguard/sqliteguardtest"
)

// The admission journal keeps busy_timeout on a pooled connection that
// database/sql replaces, both on a fresh journal (whose WAL switch discards
// its own connection) and on an existing one. It was set once with db.Exec
// and reapplied by hand after the WAL switch.
func TestAdmissionJournalReplacementConnectionKeepsBusyTimeout(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "admission.db"))
	for _, create := range []bool{true, false} {
		db, err := s.open(t.Context(), create)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]int{"busy_timeout": defaultJournalBusyTimeoutMillis}
		sqliteguardtest.RequirePragmas(t, db, want)
		sqliteguardtest.ReplacePooledConnection(t, db)
		sqliteguardtest.RequirePragmas(t, db, want)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// The production default is exactly 5000 ms, and the test-only override is
// what lets a deliberately contended journal report busy without that wait.
func TestBusyTimeoutProductionDefaultAndOverride(t *testing.T) {
	if defaultJournalBusyTimeoutMillis != 5000 {
		t.Fatalf("production busy timeout = %d ms, want 5000", defaultJournalBusyTimeoutMillis)
	}
	if got := New("unused").busyTimeoutMillis(); got != 5000 {
		t.Fatalf("default busy timeout = %d ms, want 5000", got)
	}
	s := NewWithBusyTimeoutForTest(filepath.Join(t.TempDir(), "admission.db"), 40*time.Millisecond)
	if got := s.busyTimeoutMillis(); got != 40 {
		t.Fatalf("overridden busy timeout = %d ms, want 40", got)
	}
	db, err := s.open(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	sqliteguardtest.RequirePragmas(t, db, map[string]int{"busy_timeout": 40})
}
