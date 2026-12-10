// Package contracttest defines the behavioral knowledge contract shared by
// weft's local and cloud plugins. Plugin test drivers must implement these
// methods through the public knowledge actions; the driver may only normalize
// provider-specific response envelopes into core knowledge types.
package contracttest

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/core/knowledge"
)

// Driver exercises one isolated knowledge store through the public knowledge
// action surface. Subject returns the provider-created project/subject scope.
type Driver interface {
	Subject() string
	Decide(context.Context, knowledge.CaptureOp) (*knowledge.Decision, error)
	Relate(context.Context, knowledge.RelateOp) (*knowledge.Relationship, error)
	Get(context.Context, string) (*knowledge.Decision, error)
	Search(context.Context, knowledge.SearchOp) (*knowledge.SearchResult, error)
	Context(context.Context, string, string) (*knowledge.ContextResult, error)
	HistoryCount(context.Context, string) (int, error)
}

// Factory creates a fresh driver and isolated backing store for each scenario.
type Factory func(*testing.T) Driver

// Run executes the cross-plugin decision-supersession behavior contract. Its
// certification boundary is the Driver returned by factory: a substituted
// dependency is certified only as part of that driver and does not establish
// the behavior of the underlying dependency it replaces.
func Run(t *testing.T, factory Factory) {
	t.Helper()

	t.Run("ranked_or_search", func(t *testing.T) {
		driver := factory(t)
		python := mustDecide(t, driver, knowledge.CaptureOp{
			Subject: driver.Subject(), Title: "Python dependency policy",
			Description: "Pin package versions for reproducible environments.",
			Kind:        "technical", Rationale: "Keep environments reproducible.", Source: knowledge.SourceHuman,
		})
		mustDecide(t, driver, knowledge.CaptureOp{
			Subject: driver.Subject(), Title: "Go toolchain version pin",
			Description: "Use GOTOOLCHAIN for compiler selection.",
			Kind:        "technical", Rationale: "Keep compiler selection stable.", Source: knowledge.SourceAgent,
		})
		mustDecide(t, driver, knowledge.CaptureOp{
			Subject: driver.Subject(), Title: "Build workflow",
			Description: "General release notes.",
			Kind:        "process", Rationale: "No language policy here.", Source: knowledge.SourceHuman,
		})

		positive := mustSearch(t, driver, knowledge.SearchOp{
			Query: "python", Filters: knowledge.SearchFilters{Subject: driver.Subject(), Limit: 10},
		})
		if len(positive.Items) == 0 {
			t.Fatal("positive-control search returned 0 rows")
		}

		multi := mustSearch(t, driver, knowledge.SearchOp{
			Query:   "python build tooling dependency",
			Filters: knowledge.SearchFilters{Subject: driver.Subject(), Limit: 10},
		})
		if len(multi.Items) == 0 {
			t.Fatal("multi-term natural-language search returned 0 rows; want ranked OR matches")
		}
		if multi.Items[0].ID != python.ID {
			t.Errorf("first ranked result = %q, want highest-coverage Python decision %q", multi.Items[0].ID, python.ID)
		}
		if len(multi.Items) > 1 && multi.Items[0].Score <= multi.Items[1].Score {
			t.Errorf("top scores = %v then %v, want higher distinct-term coverage first", multi.Items[0].Score, multi.Items[1].Score)
		}
		if multi.TotalCount != 2 || multi.CorpusSize != 3 {
			t.Errorf("multi-term counts = total %d, corpus %d; want 2, 3", multi.TotalCount, multi.CorpusSize)
		}
		if multi.Message != knowledge.SearchResultMessage(multi.TotalCount, multi.CorpusSize) {
			t.Errorf("multi-term message = %q, want shared message", multi.Message)
		}

		zero := mustSearch(t, driver, knowledge.SearchOp{
			Query: "zzzzzznomatchzzzzzz", Filters: knowledge.SearchFilters{Subject: driver.Subject(), Limit: 10},
		})
		if zero.TotalCount != 0 || zero.CorpusSize != 3 || len(zero.Items) != 0 {
			t.Errorf("negative-control result = %d items, total %d, corpus %d; want 0, 0, 3", len(zero.Items), zero.TotalCount, zero.CorpusSize)
		}
		for _, phrase := range []string{"no prior decision exists", "terms are too specific", "has not reached the search projection", "positive-control query"} {
			if !strings.Contains(zero.Message, phrase) {
				t.Errorf("negative-control message = %q, want phrase %q", zero.Message, phrase)
			}
		}
	})

	t.Run("retains_marks_and_points", func(t *testing.T) {
		driver := factory(t)
		token := "supersession-contract-shared-token"

		old := mustDecide(t, driver, knowledge.CaptureOp{
			Subject:      driver.Subject(),
			Title:        token + " old decision",
			Description:  "retained old decision body",
			Kind:         "technical",
			Rationale:    "retained old rationale",
			Alternatives: []string{"retained alternative"},
			Source:       knowledge.SourceAgent,
		})
		replacement := mustDecide(t, driver, knowledge.CaptureOp{
			Subject:     driver.Subject(),
			Title:       token + " replacement decision",
			Description: "current replacement body",
			Kind:        "technical",
			Rationale:   "replacement rationale",
			Source:      knowledge.SourceHuman,
		})

		beforeHistory := mustHistoryCount(t, driver, old.ID)
		relation := mustRelate(t, driver, knowledge.RelateOp{
			SourceID:   replacement.ID,
			SourceKind: "decision",
			TargetID:   old.ID,
			TargetKind: "decision",
			Relation:   knowledge.RelationSupersedes,
			Context:    "replace the obsolete answer",
		})
		assertRelation(t, relation, replacement.ID, old.ID)

		gotOld := mustGet(t, driver, old.ID)
		if gotOld.Status != knowledge.StatusSuperseded {
			t.Errorf("old status = %q, want %q", gotOld.Status, knowledge.StatusSuperseded)
		}
		if gotOld.SupersededBy != replacement.ID {
			t.Errorf("superseded_by = %q, want %q", gotOld.SupersededBy, replacement.ID)
		}
		if gotOld.Description != old.Description || gotOld.Rationale != old.Rationale {
			t.Errorf("retained body changed: got description=%q rationale=%q; want description=%q rationale=%q",
				gotOld.Description, gotOld.Rationale, old.Description, old.Rationale)
		}
		if len(gotOld.Alternatives) != 1 || gotOld.Alternatives[0] != "retained alternative" {
			t.Errorf("retained alternatives = %#v, want [retained alternative]", gotOld.Alternatives)
		}
		if gotOld.Source != knowledge.SourceAgent {
			t.Errorf("old source = %q, want %q", gotOld.Source, knowledge.SourceAgent)
		}

		// Negative control: targeted marking must not retire every decision in
		// the same store. The replacement remains current and has no pointer.
		gotReplacement := mustGet(t, driver, replacement.ID)
		if gotReplacement.Status == knowledge.StatusSuperseded {
			t.Errorf("replacement status = %q, want a current status", gotReplacement.Status)
		}
		if gotReplacement.SupersededBy != "" {
			t.Errorf("replacement superseded_by = %q, want empty", gotReplacement.SupersededBy)
		}

		search := mustSearch(t, driver, knowledge.SearchOp{
			Query: token,
			Filters: knowledge.SearchFilters{
				Subject: driver.Subject(),
				Status:  knowledge.StatusSuperseded,
				Limit:   20,
			},
		})
		if len(search.Items) != 1 || search.Items[0].ID != old.ID {
			t.Errorf("superseded search IDs = %v, want only %q", itemIDs(search.Items), old.ID)
		}

		contextResult := mustContext(t, driver, old.ID, "decision")
		if countRelation(contextResult.Relationships, replacement.ID, old.ID) != 1 {
			t.Errorf("context supersedes relationships = %#v, want exactly %s -> %s",
				contextResult.Relationships, replacement.ID, old.ID)
		}

		afterHistory := mustHistoryCount(t, driver, old.ID)
		if afterHistory <= beforeHistory {
			t.Errorf("history count after supersession = %d, want greater than baseline %d", afterHistory, beforeHistory)
		}

		// Exact retry is idempotent: no duplicate edge or history entry.
		mustRelate(t, driver, knowledge.RelateOp{
			SourceID:   replacement.ID,
			SourceKind: "decision",
			TargetID:   old.ID,
			TargetKind: "decision",
			Relation:   knowledge.RelationSupersedes,
		})
		retryContext := mustContext(t, driver, old.ID, "decision")
		if countRelation(retryContext.Relationships, replacement.ID, old.ID) != 1 {
			t.Errorf("retry produced duplicate/missing relationship: %#v", retryContext.Relationships)
		}
		if got := mustHistoryCount(t, driver, old.ID); got != afterHistory {
			t.Errorf("history count after retry = %d, want unchanged %d", got, afterHistory)
		}
	})

	t.Run("rejects_conflicting_replacement", func(t *testing.T) {
		driver := factory(t)
		ctx := context.Background()
		target := mustSimpleDecision(t, driver, "conflict target")
		first := mustSimpleDecision(t, driver, "first replacement")
		second := mustSimpleDecision(t, driver, "second replacement")
		mustRelate(t, driver, supersedes(first.ID, target.ID))
		if _, err := driver.Relate(ctx, supersedes(second.ID, target.ID)); err == nil {
			t.Fatal("second replacement succeeded, want conflict")
		}
	})

	t.Run("rejects_missing_and_self", func(t *testing.T) {
		driver := factory(t)
		ctx := context.Background()
		decision := mustSimpleDecision(t, driver, "reference decision")
		if _, err := driver.Relate(ctx, supersedes(decision.ID, decision.ID)); err == nil {
			t.Fatal("self-supersession succeeded, want invalid error")
		}
		if _, err := driver.Relate(ctx, supersedes(decision.ID, "missing-target")); err == nil {
			t.Fatal("missing target supersession succeeded, want not-found error")
		}
		if _, err := driver.Relate(ctx, supersedes("missing-source", decision.ID)); err == nil {
			t.Fatal("missing source supersession succeeded, want not-found error")
		}
	})

	t.Run("blocks_cycles_and_allows_chains", func(t *testing.T) {
		driver := factory(t)
		ctx := context.Background()
		a := mustSimpleDecision(t, driver, "chain A")
		b := mustSimpleDecision(t, driver, "chain B")
		c := mustSimpleDecision(t, driver, "chain C")

		mustRelate(t, driver, supersedes(b.ID, a.ID))
		if _, err := driver.Relate(ctx, supersedes(a.ID, b.ID)); err == nil {
			t.Fatal("cycle-closing edge from retired A succeeded")
		}
		mustRelate(t, driver, supersedes(c.ID, b.ID))
		if got := mustGet(t, driver, b.ID); got.SupersededBy != c.ID {
			t.Errorf("valid chain did not retire B: superseded_by = %q, want %q", got.SupersededBy, c.ID)
		}
	})
}

func supersedes(sourceID, targetID string) knowledge.RelateOp {
	return knowledge.RelateOp{
		SourceID:   sourceID,
		SourceKind: "decision",
		TargetID:   targetID,
		TargetKind: "decision",
		Relation:   knowledge.RelationSupersedes,
	}
}

func mustSimpleDecision(t *testing.T, driver Driver, title string) *knowledge.Decision {
	t.Helper()
	return mustDecide(t, driver, knowledge.CaptureOp{
		Subject: driver.Subject(), Title: title, Description: title + " body",
		Kind: "technical", Rationale: title + " rationale", Source: knowledge.SourceHuman,
	})
}

func mustDecide(t *testing.T, driver Driver, op knowledge.CaptureOp) *knowledge.Decision {
	t.Helper()
	decision, err := driver.Decide(context.Background(), op)
	if err != nil {
		t.Fatalf("decide %q: %v", op.Title, err)
	}
	if decision == nil || decision.ID == "" {
		t.Fatalf("decide %q returned no decision ID", op.Title)
	}
	return decision
}

func mustRelate(t *testing.T, driver Driver, op knowledge.RelateOp) *knowledge.Relationship {
	t.Helper()
	relation, err := driver.Relate(context.Background(), op)
	if err != nil {
		t.Fatalf("relate %s -> %s: %v", op.SourceID, op.TargetID, err)
	}
	if relation == nil {
		t.Fatalf("relate %s -> %s returned nil", op.SourceID, op.TargetID)
	}
	return relation
}

func mustGet(t *testing.T, driver Driver, id string) *knowledge.Decision {
	t.Helper()
	decision, err := driver.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("get %s: %v", id, err)
	}
	if decision == nil {
		t.Fatalf("get %s returned nil", id)
	}
	return decision
}

func mustSearch(t *testing.T, driver Driver, op knowledge.SearchOp) *knowledge.SearchResult {
	t.Helper()
	result, err := driver.Search(context.Background(), op)
	if err != nil {
		t.Fatalf("search %q: %v", op.Query, err)
	}
	if result == nil {
		t.Fatalf("search %q returned nil", op.Query)
	}
	return result
}

func mustContext(t *testing.T, driver Driver, id, kind string) *knowledge.ContextResult {
	t.Helper()
	result, err := driver.Context(context.Background(), id, kind)
	if err != nil {
		t.Fatalf("context %s: %v", id, err)
	}
	if result == nil {
		t.Fatalf("context %s returned nil", id)
	}
	return result
}

func mustHistoryCount(t *testing.T, driver Driver, id string) int {
	t.Helper()
	count, err := driver.HistoryCount(context.Background(), id)
	if err != nil {
		t.Fatalf("history %s: %v", id, err)
	}
	return count
}

func assertRelation(t *testing.T, got *knowledge.Relationship, sourceID, targetID string) {
	t.Helper()
	if got.SourceID != sourceID || got.TargetID != targetID || got.Relation != knowledge.RelationSupersedes {
		t.Errorf("relation = %s --%s--> %s, want %s --%s--> %s",
			got.SourceID, got.Relation, got.TargetID, sourceID, knowledge.RelationSupersedes, targetID)
	}
}

func countRelation(relations []knowledge.Relationship, sourceID, targetID string) int {
	count := 0
	for _, relation := range relations {
		if relation.SourceID == sourceID && relation.TargetID == targetID && relation.Relation == knowledge.RelationSupersedes {
			count++
		}
	}
	return count
}

func itemIDs(items []knowledge.SearchItem) string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return fmt.Sprint(ids)
}
