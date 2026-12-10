package escalation

import (
	"path/filepath"
	"sort"
	"testing"
)

// daemonContextAllowlist is the EXACT set of user tables a fresh daemon-context
// store (.weft/daemon.db) is permitted to materialize. This is the runtime
// counterpart to the storage-bounded-contexts partition: the daemon/C2 context
// owns escalation state and nothing else. In particular it must never
// materialize the quest tables ({quests,strands,quest_journal}) — those belong
// to the core quest context (.weft/quest.db) — nor any SDLC-local table.
//
// If a new daemon-context table is legitimately added, extend this allowlist in
// the same change that adds it; do not weaken the exact-match assertion. That is
// the whole point of the guard.
var daemonContextAllowlist = PhysicalTableNames()

// listUserTables returns the user tables materialized in the store's database
// (excluding SQLite-internal sqlite_* tables), sorted.
func listUserTables(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.db.Query(
		`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatalf("listing tables: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("scanning table name: %v", err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating table names: %v", err)
	}
	sort.Strings(names)
	return names
}

// TestDaemonSchemaAllowlist_ExactTableSet asserts a freshly created daemon store
// materializes EXACTLY the daemon-context allowlist and nothing else. A
// file-backed DB is used (not ":memory:") so the assertion is made against a
// real on-disk daemon.db, matching the bounded-context acceptance criterion.
// NewStore does not create parent directories, so the DB is placed directly in
// the temp dir rather than a nested .weft/ subdir.
func TestDaemonSchemaAllowlist_ExactTableSet(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "daemon.db")
	s, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	got := listUserTables(t, s)

	want := append([]string(nil), daemonContextAllowlist...)
	sort.Strings(want)

	if len(got) != len(want) {
		t.Fatalf("daemon.db table set mismatch:\n got=%v\nwant=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("daemon.db table set mismatch:\n got=%v\nwant=%v", got, want)
		}
	}
}

// TestDaemonSchemaAllowlist_NoQuestTables is the AC's hard cross-context
// guard: the daemon context must never materialize quest tables. Kept as a
// distinct, explicitly-named test so a regression that leaks a quest table into
// daemon.db fails with an unambiguous signal, independent of the exact-set test.
func TestDaemonSchemaAllowlist_NoQuestTables(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "daemon.db")
	s, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	got := listUserTables(t, s)
	present := make(map[string]bool, len(got))
	for _, n := range got {
		present[n] = true
	}
	for _, forbidden := range []string{"quests", "strands", "quest_journal"} {
		if present[forbidden] {
			t.Fatalf("daemon.db must not materialize quest table %q; got table set %v", forbidden, got)
		}
	}
}
