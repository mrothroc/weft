package quest

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func newMigrateTestStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), ".weft", "quest.db")
	s, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// TestMigrateInsertPreservesIDAndTimestamps proves the verbatim-insert path
// keeps the supplied id, created_at, and updated_at byte-for-byte and preserves
// nullable parent fields (NULL stays NULL, value stays value).
func TestMigrateInsertPreservesIDAndTimestamps(t *testing.T) {
	s := newMigrateTestStore(t)
	ctx := context.Background()

	const (
		parentID   = "QUESTPARENT000000000000000000000"
		childID    = "QUESTCHILD0000000000000000000000"
		created    = "2023-01-02T03:04:05.123456789Z"
		updated    = "2023-06-07T08:09:10.987654321Z"
		strandID   = "STRAND00000000000000000000000000"
		journalID  = "JOURNAL0000000000000000000000000"
		jCreatedAt = "2023-06-07T08:10:00Z"
	)

	err := s.MigrateInsert(ctx, func(tx *MigrateTx) error {
		// Child inserted BEFORE its parent: deferred FKs must accept it.
		if err := tx.InsertQuestRow(QuestRow{
			ID: childID, Workstream: "main", Name: "child",
			Status: string(QuestStatusActive), CreatedAt: created, UpdatedAt: updated,
			ParentQuestID: sql.NullString{String: parentID, Valid: true},
		}); err != nil {
			return err
		}
		if err := tx.InsertQuestRow(QuestRow{
			ID: parentID, Workstream: "main", Name: "parent",
			Status: string(QuestStatusActive), CreatedAt: created, UpdatedAt: updated,
		}); err != nil {
			return err
		}
		if err := tx.InsertStrandRow(StrandRow{
			ID: strandID, QuestID: parentID, Name: "s",
			Status: string(StrandStatusActive), CreatedAt: created, UpdatedAt: updated,
		}); err != nil {
			return err
		}
		return tx.InsertJournalRow(JournalRow{
			ID: journalID, QuestID: parentID,
			StrandID:  sql.NullString{String: strandID, Valid: true},
			EventType: JournalEventQuestNew, PayloadJSON: `{"k":"v"}`, CreatedAt: jCreatedAt,
		})
	})
	if err != nil {
		t.Fatalf("MigrateInsert: %v", err)
	}

	// Verify timestamps are preserved verbatim by reading the raw stored strings.
	var gotCreated, gotUpdated string
	if err := s.db.QueryRowContext(ctx,
		`SELECT created_at, updated_at FROM quests WHERE id = ?`, parentID).
		Scan(&gotCreated, &gotUpdated); err != nil {
		t.Fatalf("reading raw timestamps: %v", err)
	}
	if gotCreated != created {
		t.Fatalf("created_at = %q, want %q", gotCreated, created)
	}
	if gotUpdated != updated {
		t.Fatalf("updated_at = %q, want %q", gotUpdated, updated)
	}

	// Parent pointer preserved.
	child, err := s.GetQuest(ctx, childID)
	if err != nil {
		t.Fatalf("GetQuest child: %v", err)
	}
	if child.ParentQuestID == nil || *child.ParentQuestID != parentID {
		t.Fatalf("child parent_quest_id = %v, want %q", child.ParentQuestID, parentID)
	}

	// Parent has no parent (NULL preserved).
	parent, err := s.GetQuest(ctx, parentID)
	if err != nil {
		t.Fatalf("GetQuest parent: %v", err)
	}
	if parent.ParentQuestID != nil {
		t.Fatalf("parent parent_quest_id = %v, want nil", parent.ParentQuestID)
	}

	// No FK violations.
	viols, err := s.ForeignKeyCheck(ctx)
	if err != nil {
		t.Fatalf("ForeignKeyCheck: %v", err)
	}
	if len(viols) != 0 {
		t.Fatalf("expected no FK violations, got %+v", viols)
	}
}

// TestMigrateInsertDeferredFKStillEnforcesAtCommit proves that deferring FKs
// does not disable them: a row referencing a parent that is genuinely absent
// from the batch fails at COMMIT.
func TestMigrateInsertDeferredFKStillEnforcesAtCommit(t *testing.T) {
	s := newMigrateTestStore(t)
	ctx := context.Background()

	err := s.MigrateInsert(ctx, func(tx *MigrateTx) error {
		// Strand references a quest that is never inserted.
		return tx.InsertStrandRow(StrandRow{
			ID: "STRANDX0000000000000000000000000", QuestID: "MISSINGQUEST00000000000000000000",
			Name: "s", Status: string(StrandStatusActive),
			CreatedAt: "2023-01-01T00:00:00Z", UpdatedAt: "2023-01-01T00:00:00Z",
		})
	})
	if err == nil {
		t.Fatal("expected commit-time FK violation for strand with absent quest, got nil")
	}

	// The failed transaction must not have persisted the row.
	n, err := s.CountStrands(ctx)
	if err != nil {
		t.Fatalf("CountStrands: %v", err)
	}
	if n != 0 {
		t.Fatalf("expected 0 strands after rolled-back insert, got %d", n)
	}
}
