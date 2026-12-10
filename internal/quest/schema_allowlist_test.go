package quest

import (
	"sort"
	"testing"
)

// questContextAllowlist is the EXACT set of user tables a fresh core quest-context
// store (.weft/quest.db) is permitted to materialize. This is the runtime
// counterpart to the storage-bounded-contexts partition: the quest context owns
// its focus-tracking tables and nothing else — in particular no SDLC-local
// table and no daemon-context table.
//
// TestSchemaTablesExactly (store_test.go) already pins the exact set. This
// allowlist + the negative guard below make the partition boundary explicit and
// symmetric with the daemon and SDLC store guards, so a regression that leaks a
// foreign-context table into quest.db fails with an unambiguous signal.
var questContextAllowlist = []string{
	"_quest_meta",
	"quest_journal",
	"quests",
	"strands",
}

// TestQuestSchemaAllowlist_NoForeignContextTables asserts a fresh quest.db does
// not materialize any table outside the quest-context allowlist — specifically
// no SDLC-local tables and no daemon-context table. It complements the
// exact-set TestSchemaTablesExactly with an explicitly named cross-context
// guard.
func TestQuestSchemaAllowlist_NoForeignContextTables(t *testing.T) {
	s := newTestStore(t)
	got := listTables(t, s)

	allowed := make(map[string]bool, len(questContextAllowlist))
	for _, n := range questContextAllowlist {
		allowed[n] = true
	}

	// Sample of foreign-context tables that must never appear in quest.db.
	// The exact-set assertion below catches ANY foreign table; these named
	// checks make the most likely regressions (SDLC/daemon leakage) legible.
	for _, foreign := range []string{"tasks", "task_queue", "projects", "releases", "escalations"} {
		if allowed[foreign] {
			t.Fatalf("test bug: %q is in the quest allowlist but is treated as foreign", foreign)
		}
		for _, name := range got {
			if name == foreign {
				t.Fatalf("quest.db must not materialize foreign-context table %q; got table set %v", foreign, got)
			}
		}
	}

	// Exact-set guard: the materialized set must equal the allowlist exactly —
	// no foreign table may leak in, and no quest table may silently disappear.
	want := append([]string(nil), questContextAllowlist...)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("quest.db table set mismatch:\n got=%v\nwant=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("quest.db table set mismatch:\n got=%v\nwant=%v", got, want)
		}
	}
}
