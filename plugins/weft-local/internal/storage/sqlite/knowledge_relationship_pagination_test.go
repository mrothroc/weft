package sqlite

import (
	"context"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// TestListRelationships_OffsetOnly guards the recurring SQLite bug class where
// an OFFSET clause is emitted without a preceding LIMIT (a syntax error). An
// offset-only filter (Offset>0, Limit<=0) must page correctly, not error.
func TestListRelationships_OffsetOnly(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	for i, tgt := range []string{"t1", "t2", "t3"} {
		if _, err := store.CreateRelationship(ctx, model.CreateRelationship{
			SourceID:     "src",
			SourceType:   "task",
			TargetID:     tgt,
			TargetType:   "task",
			RelationType: "related",
			Description:  "rel",
		}); err != nil {
			t.Fatalf("CreateRelationship %d: %v", i, err)
		}
	}

	// Offset-only: skip the first row, no LIMIT supplied. Before the fix this
	// produced "OFFSET" with no LIMIT and failed with a SQLite syntax error.
	got, err := store.ListRelationships(ctx, storage.KnowledgeRelFilter{
		SourceID: "src",
		Offset:   1,
	})
	if err != nil {
		t.Fatalf("ListRelationships offset-only: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("offset-only returned %d relationships, want 2 (3 created, 1 skipped)", len(got))
	}
}
