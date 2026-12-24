package sqlite

import (
	"path/filepath"
	"sort"
	"testing"
)

// sdlcContextAllowlist is the EXACT set of user tables a fresh weft-local
// SDLC-context store (.weft/sdlc.db) is permitted to materialize after the
// full migration chain runs to the current SchemaVersion. This is the runtime
// counterpart to the storage-bounded-contexts partition: the SDLC-local context
// owns projects/releases/epics/tasks/task_queue/… and must NOT own the quest
// tables ({quests,strands,quest_journal}) — those belong to the core quest
// context (.weft/quest.db).
//
// If a migration legitimately adds an SDLC-context table, extend this allowlist
// in the same change that adds it; do not weaken the exact-match assertion. That
// is the whole point of the guard — it is a durable partition boundary, not a
// snapshot of today's row count.
var sdlcContextAllowlist = []string{
	"_weft_meta",
	"adhoc_task_guards",
	"adhoc_effect_consumptions", "adhoc_task_incarnations", "adhoc_issuer_provenance",
	"adhoc_task_receipts",
	"agents",
	"cost_records",
	"decisions",
	"design_approval_grandfathers",
	"design_operator_overrides",
	"design_review_attestations",
	"designs",
	"dispatch_session_reservations",
	"dispatch_lifecycle_handles",
	"dispatch_lifecycle_receipts",
	"dispatch_pool_adoptions",
	"dispatch_pool_receipts",
	"epics",
	"external_effect_pre_entry_decisions",
	"gate_checkpoints",
	"interchange_imports",
	"knowledge_history",
	"knowledge_relationships",
	"pending_escalations",
	"decision_consumption_claims", "task_decisions", "task_decision_revisions", "decision_run_authorizations", "decision_selection_authorizations", "decision_publication_receipts", "decision_settlement_receipts",
	"projects",
	"release_dependencies",
	"releases",
	"release_code_review_deferrals",
	"release_review_attempts",
	"release_review_decisions",
	"review_results",
	"task_dependencies",
	"task_progress",
	"task_queue",
	"tmpdir_recovery_discards",
	"task_completion_locks",
	"task_status_log",
	"tasks",
	"user_journeys",
	"work_logs",
	"human_decision_requests",
	"run_continuations",
	"run_environment_problems",
	"worktree_clearance_holds",
	"work_sessions",
	"workspace_assignments",
	"workspaces",
	"worker_liveness",
	"worker_process_holds",
	"worker_process_launches",
	"worker_process_recovery_operations",
	"decision_migration_control", "decision_migration_records", "decision_migration_receipts",
}

// listSDLCUserTables returns the user tables materialized in the store's
// database (excluding SQLite-internal sqlite_* tables), sorted.
func listSDLCUserTables(t *testing.T, s *SQLiteStore) []string {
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

// newAllowlistTestStore opens a fresh file-backed sdlc.db in a temp dir. A file
// path (not ":memory:") is used so the assertion is made against a real on-disk
// .weft/sdlc.db that has run the full migration chain, matching the
// bounded-context acceptance criterion.
func newAllowlistTestStore(t *testing.T) *SQLiteStore {
	t.Helper()
	dir := t.TempDir()
	s, err := New(filepath.Join(dir, ".weft", "sdlc.db"), dir, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// TestSDLCSchemaAllowlist_NoQuestTables is the AC's hard requirement: a fresh
// weft-local/sdlc.db has NO quest tables. Kept as a distinct, explicitly-named
// test so a regression that re-adds quest ownership to the SDLC store fails with
// an unambiguous signal, independent of the exact-set test below.
func TestSDLCSchemaAllowlist_NoQuestTables(t *testing.T) {
	s := newAllowlistTestStore(t)
	got := listSDLCUserTables(t, s)

	present := make(map[string]bool, len(got))
	for _, n := range got {
		present[n] = true
	}
	for _, forbidden := range []string{"quests", "strands", "quest_journal"} {
		if present[forbidden] {
			t.Fatalf("sdlc.db must not materialize quest table %q; got table set %v", forbidden, got)
		}
	}
}

// TestSDLCSchemaAllowlist_ExactTableSet asserts a freshly created SDLC store
// materializes EXACTLY the SDLC-context allowlist and nothing else. This pins
// the partition boundary from both sides: no quest/daemon table may leak in, and
// no SDLC table may silently disappear.
func TestSDLCSchemaAllowlist_ExactTableSet(t *testing.T) {
	s := newAllowlistTestStore(t)
	got := listSDLCUserTables(t, s)

	want := append([]string(nil), sdlcContextAllowlist...)
	sort.Strings(want)

	if len(got) != len(want) {
		t.Fatalf("sdlc.db table set mismatch:\n got=%v\nwant=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sdlc.db table set mismatch:\n got=%v\nwant=%v", got, want)
		}
	}
}
