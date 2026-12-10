package sqlite

import (
	"context"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestSearchDecisionsReturnsEmptyWhenDecisionsTableMissing(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	if _, err := store.DB().ExecContext(ctx, `DROP TABLE decisions`); err != nil {
		t.Fatalf("drop decisions table: %v", err)
	}

	got, err := store.SearchDecisions(ctx, storage.DecisionSearchFilter{Query: "anything", Limit: 10})
	if err != nil {
		t.Fatalf("SearchDecisions: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("SearchDecisions returned %d decisions, want 0", len(got))
	}
}

func TestSearchDecisionsTokenizesMultiTermQuery(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Decision tokenized search"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// The two query terms live in DIFFERENT fields and are never adjacent, so a
	// single whole-query LIKE ("%alpha beta%") would match neither field. Ranked
	// per-term OR matching returns this decision first because it covers both
	// terms.
	want, err := store.CreateDecision(ctx, model.CreateDecision{
		ProjectID:    project.ID,
		Title:        "alpha migration plan",
		Description:  "storage backend rollout",
		Rationale:    "the beta rollout retries on conflict",
		DecidedBy:    model.DecidedByHuman,
		DecisionType: model.DecisionTypeTechnical,
	})
	if err != nil {
		t.Fatalf("CreateDecision want: %v", err)
	}
	// Decoy contains only "alpha", not "beta"; OR matching admits it after the
	// higher-coverage result.
	decoy, err := store.CreateDecision(ctx, model.CreateDecision{
		ProjectID:    project.ID,
		Title:        "alpha only decoy",
		Description:  "no second term here",
		Rationale:    "unrelated rationale",
		DecidedBy:    model.DecidedByAgent,
		DecisionType: model.DecisionTypeTechnical,
	})
	if err != nil {
		t.Fatalf("CreateDecision decoy: %v", err)
	}

	got, err := store.SearchDecisions(ctx, storage.DecisionSearchFilter{Query: "alpha beta", ProjectID: project.ID, Limit: 10})
	if err != nil {
		t.Fatalf("SearchDecisions: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("SearchDecisions returned %d decisions, want 2; decoy ID %q", len(got), decoy.ID)
	}
	if got[0].ID != want.ID {
		t.Fatalf("SearchDecisions returned ID %q, want %q", got[0].ID, want.ID)
	}
}

func TestSearchDecisionsEmptyQueryReturnsEmpty(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Decision empty query"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if _, err := store.CreateDecision(ctx, model.CreateDecision{
		ProjectID:    project.ID,
		Title:        "some decision",
		Description:  "some description",
		Rationale:    "some rationale",
		DecidedBy:    model.DecidedByHuman,
		DecisionType: model.DecisionTypeTechnical,
	}); err != nil {
		t.Fatalf("CreateDecision: %v", err)
	}

	got, err := store.SearchDecisions(ctx, storage.DecisionSearchFilter{Query: "   ", ProjectID: project.ID, Limit: 10})
	if err != nil {
		t.Fatalf("SearchDecisions: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("SearchDecisions(whitespace) returned %d decisions, want 0", len(got))
	}
}
