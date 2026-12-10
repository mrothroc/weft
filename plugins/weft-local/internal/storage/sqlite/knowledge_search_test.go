package sqlite

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestSearchKnowledgeSnippetSelectsBestPerTermField(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Knowledge search"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if _, err := store.CreateDecision(ctx, model.CreateDecision{
		ProjectID:    project.ID,
		Title:        "SQLite migration plan",
		Description:  "Use write-ahead logging for the storage backend.",
		Rationale:    "The sqlite writer should retry transient lock conflicts before surfacing errors.",
		DecidedBy:    model.DecidedByHuman,
		DecisionType: model.DecisionTypeTechnical,
	}); err != nil {
		t.Fatalf("CreateDecision: %v", err)
	}

	got, err := store.SearchKnowledge(ctx, "sqlite retry", storage.DecisionFilter{ProjectID: project.ID, Limit: 10})
	if err != nil {
		t.Fatalf("SearchKnowledge: %v", err)
	}
	if len(got.Items) != 1 {
		t.Fatalf("SearchKnowledge returned %d items, want 1", len(got.Items))
	}
	item := got.Items[0]
	if item.MatchedOn != "rationale" {
		t.Fatalf("MatchedOn = %q, want rationale; snippet = %q", item.MatchedOn, item.Snippet)
	}
	if item.Snippet == "" {
		t.Fatal("Snippet is empty")
	}
	if !strings.Contains(strings.ToLower(item.Snippet), "retry") {
		t.Fatalf("Snippet = %q, want it to contain non-title term retry", item.Snippet)
	}
}

func TestSearchKnowledgeSeededRankedOR(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Knowledge search OR seed"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	for _, decision := range []model.CreateDecision{
		{
			ProjectID: project.ID, Title: "Python dependency policy",
			Description: "Pin package versions for reproducible environments.",
			Rationale:   "Keep environments reproducible.",
		},
		{
			ProjectID: project.ID, Title: "Go toolchain version pin",
			Description: "Use GOTOOLCHAIN for compiler selection.",
			Rationale:   "Keep compiler selection stable.",
		},
		{
			ProjectID: project.ID, Title: "Build workflow",
			Description: "General release notes.", Rationale: "No language policy here.",
		},
	} {
		if _, err := store.CreateDecision(ctx, decision); err != nil {
			t.Fatalf("CreateDecision(%q): %v", decision.Title, err)
		}
	}

	tests := []struct {
		name        string
		query       string
		wantNonzero bool
		wantFirst   string
	}{
		{name: "positive control", query: "python", wantNonzero: true, wantFirst: "Python dependency policy"},
		{name: "multi-term natural language", query: "python build tooling dependency", wantNonzero: true, wantFirst: "Python dependency policy"},
		{name: "toolchain natural language", query: "Go toolchain version pin GOTOOLCHAIN golangci-lint upgrade", wantNonzero: true, wantFirst: "Go toolchain version pin"},
		{name: "negative control", query: "zzzzzznomatchzzzzzz", wantNonzero: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := store.SearchKnowledge(ctx, tt.query, storage.DecisionFilter{ProjectID: project.ID, Limit: 10})
			if err != nil {
				t.Fatalf("SearchKnowledge(%q): %v", tt.query, err)
			}
			if tt.wantNonzero && len(got.Items) == 0 {
				t.Fatalf("multi-term natural-language query %q returned 0 rows; want >0 after OR matching", tt.query)
			}
			if !tt.wantNonzero && len(got.Items) != 0 {
				t.Fatalf("negative-control query %q returned %d rows; want 0", tt.query, len(got.Items))
			}
			if got.CorpusSize != 3 {
				t.Fatalf("corpus_size for %q = %d, want 3", tt.query, got.CorpusSize)
			}
			if got.TotalCount < len(got.Items) {
				t.Fatalf("total_count for %q = %d, below page size %d", tt.query, got.TotalCount, len(got.Items))
			}
			if tt.wantFirst != "" && got.Items[0].Title != tt.wantFirst {
				t.Fatalf("first result for %q = %q, want %q", tt.query, got.Items[0].Title, tt.wantFirst)
			}
			for i := 1; i < len(got.Items); i++ {
				if got.Items[i-1].Score < got.Items[i].Score {
					t.Fatalf("scores for %q increase at %d: %v then %v", tt.query, i, got.Items[i-1].Score, got.Items[i].Score)
				}
			}
			if !tt.wantNonzero {
				for _, phrase := range []string{"no prior decision exists", "terms are too specific", "has not reached the search projection", "positive-control query"} {
					if !strings.Contains(got.Message, phrase) {
						t.Errorf("zero-result message = %q, want phrase %q", got.Message, phrase)
					}
				}
			}
		})
	}
}

func TestSearchKnowledgeSnippetWindowAnchorsDeepMatch(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Knowledge search window"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	description := strings.Repeat("context ", 35) + "needle appears near the middle of the selected search window " + strings.Repeat("tail ", 30)
	if _, err := store.CreateDecision(ctx, model.CreateDecision{
		ProjectID:    project.ID,
		Title:        "Deep description match",
		Description:  description,
		Rationale:    "No matching term here.",
		DecidedBy:    model.DecidedByAgent,
		DecisionType: model.DecisionTypeTechnical,
	}); err != nil {
		t.Fatalf("CreateDecision: %v", err)
	}

	got, err := store.SearchKnowledge(ctx, "needle", storage.DecisionFilter{ProjectID: project.ID, Limit: 10})
	if err != nil {
		t.Fatalf("SearchKnowledge: %v", err)
	}
	if len(got.Items) != 1 {
		t.Fatalf("SearchKnowledge returned %d items, want 1", len(got.Items))
	}
	item := got.Items[0]
	if item.MatchedOn != "description" {
		t.Fatalf("MatchedOn = %q, want description; snippet = %q", item.MatchedOn, item.Snippet)
	}
	if !strings.Contains(item.Snippet, "needle") {
		t.Fatalf("Snippet = %q, want it to contain deep match needle", item.Snippet)
	}
	if len(item.Snippet) > 206 {
		t.Fatalf("Snippet length = %d, want <= 206; snippet = %q", len(item.Snippet), item.Snippet)
	}
}

func TestSearchKnowledgeSnippetWindowKeepsUTF8Valid(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Knowledge search unicode"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	term := "crème"
	description := strings.Repeat("préface ", 35) + term + " anchors a multibyte search window " + strings.Repeat("suite ", 30)
	if _, err := store.CreateDecision(ctx, model.CreateDecision{
		ProjectID:    project.ID,
		Title:        "Unicode description match",
		Description:  description,
		Rationale:    "No matching term here.",
		DecidedBy:    model.DecidedByAgent,
		DecisionType: model.DecisionTypeTechnical,
	}); err != nil {
		t.Fatalf("CreateDecision: %v", err)
	}

	got, err := store.SearchKnowledge(ctx, term, storage.DecisionFilter{ProjectID: project.ID, Limit: 10})
	if err != nil {
		t.Fatalf("SearchKnowledge: %v", err)
	}
	if len(got.Items) != 1 {
		t.Fatalf("SearchKnowledge returned %d items, want 1", len(got.Items))
	}
	item := got.Items[0]
	if item.MatchedOn != "description" {
		t.Fatalf("MatchedOn = %q, want description; snippet = %q", item.MatchedOn, item.Snippet)
	}
	if !utf8.ValidString(item.Snippet) {
		t.Fatalf("Snippet is not valid UTF-8: %q", item.Snippet)
	}
	if !strings.Contains(item.Snippet, term) {
		t.Fatalf("Snippet = %q, want it to contain %q", item.Snippet, term)
	}
}

func TestSearchKnowledgeSnippetKeepsSingleTermTitleBehavior(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Knowledge search title"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	title := "sqlite " + strings.Repeat("title ", 45)
	if _, err := store.CreateDecision(ctx, model.CreateDecision{
		ProjectID:    project.ID,
		Title:        title,
		Description:  "No matching term here.",
		Rationale:    "No matching term here either.",
		DecidedBy:    model.DecidedByHuman,
		DecisionType: model.DecisionTypeTechnical,
	}); err != nil {
		t.Fatalf("CreateDecision: %v", err)
	}

	got, err := store.SearchKnowledge(ctx, "sqlite", storage.DecisionFilter{ProjectID: project.ID, Limit: 10})
	if err != nil {
		t.Fatalf("SearchKnowledge: %v", err)
	}
	if len(got.Items) != 1 {
		t.Fatalf("SearchKnowledge returned %d items, want 1", len(got.Items))
	}
	item := got.Items[0]
	if item.MatchedOn != "title" {
		t.Fatalf("MatchedOn = %q, want title", item.MatchedOn)
	}
	wantSnippet := title[:200] + "..."
	if item.Snippet != wantSnippet {
		t.Fatalf("Snippet = %q, want %q", item.Snippet, wantSnippet)
	}
}

func TestSearchKnowledgeEscapesLikeSpecialCharsLiterally(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Knowledge search LIKE escaping"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	wantDecision, err := store.CreateDecision(ctx, model.CreateDecision{
		ProjectID:    project.ID,
		Title:        "Literal LIKE characters",
		Description:  `100% cpu_load path\to\file`,
		Rationale:    `Keep 100% cpu_load path\to\file searchable as literal text.`,
		DecidedBy:    model.DecidedByHuman,
		DecisionType: model.DecisionTypeTechnical,
	})
	if err != nil {
		t.Fatalf("CreateDecision want: %v", err)
	}
	decoyDecision, err := store.CreateDecision(ctx, model.CreateDecision{
		ProjectID:    project.ID,
		Title:        "Wildcard-shaped decoy",
		Description:  "1000 abc cpuXload pathYtoYfile",
		Rationale:    "Contains lookalike text that only matches if LIKE specials are wildcards.",
		DecidedBy:    model.DecidedByAgent,
		DecisionType: model.DecisionTypeTechnical,
	})
	if err != nil {
		t.Fatalf("CreateDecision decoy: %v", err)
	}

	tests := []struct {
		name  string
		query string
	}{
		{name: "underscore is literal", query: "cpu_load"},
		{name: "percent is literal", query: "100%"},
		{name: "backslash is literal", query: `path\to\file`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := store.SearchKnowledge(ctx, tt.query, storage.DecisionFilter{ProjectID: project.ID, Limit: 10})
			if err != nil {
				t.Fatalf("SearchKnowledge(%q): %v", tt.query, err)
			}
			if len(got.Items) != 1 {
				t.Fatalf("SearchKnowledge(%q) returned %d items, want 1: %#v", tt.query, len(got.Items), got.Items)
			}
			if got.Items[0].ID != wantDecision.ID {
				t.Fatalf("SearchKnowledge(%q) returned ID %q, want %q; decoy ID %q", tt.query, got.Items[0].ID, wantDecision.ID, decoyDecision.ID)
			}
		})
	}
}

func TestSearchKnowledgeTotalCountIncludesMatchesBeyondLimit(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Knowledge search total count"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := store.CreateDecision(ctx, model.CreateDecision{
			ProjectID:    project.ID,
			Title:        "Shared total-count search term",
			Description:  "All rows match the same knowledge query.",
			Rationale:    "Count should include matches beyond the page limit.",
			DecidedBy:    model.DecidedByHuman,
			DecisionType: model.DecisionTypeTechnical,
		}); err != nil {
			t.Fatalf("CreateDecision %d: %v", i, err)
		}
	}

	got, err := store.SearchKnowledge(ctx, "total-count", storage.DecisionFilter{ProjectID: project.ID, Limit: 2})
	if err != nil {
		t.Fatalf("SearchKnowledge: %v", err)
	}
	if len(got.Items) != 2 {
		t.Fatalf("SearchKnowledge returned %d items, want limited page of 2", len(got.Items))
	}
	if got.TotalCount != 3 {
		t.Fatalf("TotalCount = %d, want 3", got.TotalCount)
	}
}

func TestSearchKnowledgeReturnsEmptyWhenDecisionsTableMissing(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	if _, err := store.DB().ExecContext(ctx, `DROP TABLE decisions`); err != nil {
		t.Fatalf("drop decisions table: %v", err)
	}

	got, err := store.SearchKnowledge(ctx, "anything", storage.DecisionFilter{Limit: 10})
	if err != nil {
		t.Fatalf("SearchKnowledge: %v", err)
	}
	if len(got.Items) != 0 {
		t.Fatalf("SearchKnowledge returned %d items, want 0", len(got.Items))
	}
	if got.TotalCount != 0 {
		t.Fatalf("TotalCount = %d, want 0", got.TotalCount)
	}
	if got.Query != "anything" {
		t.Fatalf("Query = %q, want anything", got.Query)
	}
	if got, err := store.SearchKnowledge(ctx, "anything", storage.DecisionFilter{ProjectID: "project", Limit: 10, DesignReview: true}); err == nil || got != nil {
		t.Fatalf("design review interpreted a missing corpus as an empty search: result=%+v err=%v", got, err)
	}
}
