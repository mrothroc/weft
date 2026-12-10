package quest

import (
	"context"
	"path/filepath"
	"testing"
)

// emptyParentPtr is the shape the buggy UpdateQuest path received: a non-nil
// **ParentQuestID whose inner pointer is non-nil but points at "". Callers
// express "clear the parent" this way as readily as with a nil inner pointer.
func emptyParentPtr() **string {
	empty := ""
	inner := &empty
	return &inner
}

// TestUpdateQuest_EmptyParentQuestIDStoredAsNull proves AC1/AC2: clearing a
// quest's parent by handing UpdateQuest an empty string stores SQL NULL and
// succeeds even with foreign_keys=ON (an unnormalized empty string would fail
// the FK).
func TestUpdateQuest_EmptyParentQuestIDStoredAsNull(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	parent := mustCreateQuest(t, s, CreateQuest{Name: "parent"})
	child := mustCreateQuest(t, s, CreateQuest{Name: "child", ParentQuestID: parent.ID})
	if got := rawColumn(t, s, child.ID, "parent_quest_id"); !got.Valid || got.String != parent.ID {
		t.Fatalf("precondition: child parent = %+v, want %q", got, parent.ID)
	}

	updated, err := s.UpdateQuest(ctx, child.ID, UpdateQuest{ParentQuestID: emptyParentPtr()})
	if err != nil {
		t.Fatalf("clearing parent with an empty string failed FK: %v", err)
	}
	if updated.ParentQuestID != nil {
		t.Fatalf("read-back ParentQuestID = %q, want nil", *updated.ParentQuestID)
	}
	if got := rawColumn(t, s, child.ID, "parent_quest_id"); got.Valid {
		t.Fatalf("parent_quest_id column = %q, want SQL NULL", got.String)
	}
}

// TestUpdateQuest_NonexistentParentQuestIDRefused proves a genuinely dangling
// non-empty parent is still refused by the FK (AC2), so normalization does not
// turn enforcement off.
func TestUpdateQuest_NonexistentParentQuestIDRefused(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	q := mustCreateQuest(t, s, CreateQuest{Name: "q"})

	missing := "does-not-exist"
	inner := &missing
	if _, err := s.UpdateQuest(ctx, q.ID, UpdateQuest{ParentQuestID: &inner}); err == nil {
		t.Fatal("expected FK refusal for a nonexistent non-empty parent, got nil")
	}
}

// TestCreateQuest_EmptyParentQuestIDStoredAsNull covers the create half of AC1:
// CreateQuest must not write an empty string either.
func TestCreateQuest_EmptyParentQuestIDStoredAsNull(t *testing.T) {
	s := newTestStore(t)
	q := mustCreateQuest(t, s, CreateQuest{Name: "q", ParentQuestID: ""})
	if q.ParentQuestID != nil {
		t.Fatalf("returned ParentQuestID = %q, want nil", *q.ParentQuestID)
	}
	if got := rawColumn(t, s, q.ID, "parent_quest_id"); got.Valid {
		t.Fatalf("parent_quest_id column = %q, want SQL NULL", got.String)
	}
}

// TestOpenStore_NormalizesLegacyEmptyParentQuestID proves AC4: a legacy row
// written when the FK was not enforced (parent_quest_id empty) is healed to SQL
// NULL when the store is opened, and the migration stays idempotent.
func TestOpenStore_NormalizesLegacyEmptyParentQuestID(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), ".weft", "quest.db")
	s, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("first NewStore: %v", err)
	}
	q := mustCreateQuest(t, s, CreateQuest{Name: "legacy"})

	// Simulate a legacy database: an empty-string parent coexists with a
	// schema_version below the normalizing migration. foreign_keys is
	// per-connection, so switch it off for the seed (SQLite validates the FK on
	// write, so '' would otherwise be refused before it could become legacy).
	if _, err := s.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("disable foreign_keys for seed: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE quests SET parent_quest_id = '' WHERE id = ?`, q.ID); err != nil {
		t.Fatalf("seed legacy empty parent: %v", err)
	}
	// version 2 is the schema before the version-3 parent normalization.
	legacyVersion := "2"
	if _, err := s.db.Exec(`UPDATE _quest_meta SET value = ? WHERE key = 'schema_version'`, legacyVersion); err != nil {
		t.Fatalf("seed legacy schema_version: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close seeded store: %v", err)
	}

	reopened, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("reopen NewStore (should migrate): %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })

	if got := rawColumn(t, reopened, q.ID, "parent_quest_id"); got.Valid {
		t.Fatalf("legacy parent_quest_id = %q, want SQL NULL after open", got.String)
	}
	got, err := reopened.GetQuest(context.Background(), q.ID)
	if err != nil {
		t.Fatalf("GetQuest after migration: %v", err)
	}
	if got.ParentQuestID != nil {
		t.Fatalf("read-back ParentQuestID = %q, want nil", *got.ParentQuestID)
	}

	// Idempotent: a second migration pass changes no rows.
	var before int64
	if err := reopened.db.QueryRow(`SELECT total_changes()`).Scan(&before); err != nil {
		t.Fatalf("read total_changes before rerun: %v", err)
	}
	if err := migrateSchema(context.Background(), reopened.db); err != nil {
		t.Fatalf("second migrateSchema: %v", err)
	}
	var after int64
	if err := reopened.db.QueryRow(`SELECT total_changes()`).Scan(&after); err != nil {
		t.Fatalf("read total_changes after rerun: %v", err)
	}
	if after != before {
		t.Fatalf("second migration changed rows: total_changes %d -> %d", before, after)
	}
}
