package knowledge

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

type memoryProvider struct {
	next    int
	records []*Decision
}

// captureSearcher is the locally-defined composite this test actually
// exercises (capture + search). The package-level Provider composite was
// removed once all in-tree and out-of-tree fakes were confirmed off the
// single named contract (OWI-1 follow-up); tests assert the narrow role
// interfaces or a local composite instead.
type captureSearcher interface {
	Searcher
	Capture(context.Context, CaptureOp) (*Decision, error)
}

var (
	_ ContextReader   = (*memoryProvider)(nil)
	_ Searcher        = (*memoryProvider)(nil)
	_ captureSearcher = (*memoryProvider)(nil)
)

func (p *memoryProvider) Capture(_ context.Context, op CaptureOp) (*Decision, error) {
	p.next++
	now := time.Date(2026, 6, 1, 12, p.next, 0, 0, time.UTC)
	record := &Decision{
		ID:          "rec-1",
		Subject:     op.Subject,
		Title:       op.Title,
		Description: op.Description,
		Kind:        op.Kind,
		Status:      StatusProposed,
		Rationale:   op.Rationale,
		Source:      op.Source,
		Metadata:    op.Metadata,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	p.records = append(p.records, record)
	return record, nil
}

func (p *memoryProvider) Search(_ context.Context, op SearchOp) (*SearchResult, error) {
	var items []SearchItem
	for _, record := range p.records {
		if op.Filters.Subject != "" && record.Subject != op.Filters.Subject {
			continue
		}
		if op.Filters.Kind != "" && record.Kind != op.Filters.Kind {
			continue
		}
		if !strings.Contains(strings.ToLower(record.Title), strings.ToLower(op.Query)) {
			continue
		}
		items = append(items, SearchItem{
			ID:       record.ID,
			Subject:  record.Subject,
			Kind:     record.Kind,
			Title:    record.Title,
			Snippet:  record.Description,
			Metadata: record.Metadata,
		})
	}
	return &SearchResult{Items: items, TotalCount: len(items), Query: op.Query}, nil
}

func (p *memoryProvider) Relate(context.Context, RelateOp) (*Relationship, error) {
	return nil, nil
}

func (p *memoryProvider) Context(context.Context, ContextOp) (*ContextResult, error) {
	return nil, nil
}

func (p *memoryProvider) History(context.Context, HistoryOp) ([]HistoryEntry, error) {
	return nil, nil
}

func TestProviderCapturesAndSearchesNeutralSubject(t *testing.T) {
	var provider captureSearcher = &memoryProvider{}

	captured, err := provider.Capture(context.Background(), CaptureOp{
		Subject:     "recipe:sourdough",
		Kind:        "recipe-note",
		Title:       "Use a longer autolyse",
		Description: "Improves dough extensibility.",
		Rationale:   "Prior bakes were tight.",
		Source:      "baker",
		Metadata:    map[string]any{"hydration": "78%"},
	})
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if captured.Subject != "recipe:sourdough" || captured.Kind != "recipe-note" {
		t.Fatalf("captured neutral fields = %+v", captured)
	}

	result, err := provider.Search(context.Background(), SearchOp{
		Query:   "autolyse",
		Filters: SearchFilters{Subject: "recipe:sourdough", Kind: "recipe-note"},
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if result.TotalCount != 1 || result.Items[0].Subject != "recipe:sourdough" {
		t.Fatalf("search result = %+v", result)
	}
}

func TestNeutralValidationHelpers(t *testing.T) {
	if !ValidKind("inventory-decision") || !ValidSource("planner") {
		t.Fatal("provider-defined kind/source should be accepted")
	}
	if !ValidStatus(StatusApproved) || !ValidRelation(RelationRelated) {
		t.Fatal("built-in status/relation should be valid")
	}
	if ValidStatus("domain-role") {
		t.Fatal("provider-defined role labels must not be built-in statuses")
	}
}

func TestSearchRankingHelpers(t *testing.T) {
	terms := DistinctSearchTerms("Python python BUILD build")
	if want := []string{"python", "build"}; !reflect.DeepEqual(terms, want) {
		t.Fatalf("DistinctSearchTerms = %#v, want %#v", terms, want)
	}
	if got := SearchScore(terms, "Python policy", "build tooling"); got != 7 {
		t.Fatalf("SearchScore = %v, want 7 (two terms plus one title hit)", got)
	}
	if got := SearchScore(terms, "Build policy", "unrelated"); got != 4 {
		t.Fatalf("single-term SearchScore = %v, want 4", got)
	}
}
