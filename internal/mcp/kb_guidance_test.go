package mcp

import (
	"context"
	"testing"
)

type countingKBSearcher struct {
	calls   int
	queries []string
}

func (s *countingKBSearcher) Search(_ context.Context, query string, _ string, _ int) ([]RelevantDecision, error) {
	s.calls++
	s.queries = append(s.queries, query)
	return []RelevantDecision{
		{Title: "Should not be used", Rationale: "Search should be skipped when no terms exist."},
	}, nil
}

func TestExtractRelevantDecisionTerms_OnlyStopWordsReturnsEmpty(t *testing.T) {
	terms := extractRelevantDecisionTerms("the and for create update use this that")
	if len(terms) != 0 {
		t.Fatalf("terms = %v, want none", terms)
	}
}

func TestAttachRelevantDecisions_SkipsSearchWhenNoRelevantTerms(t *testing.T) {
	searcher := &countingKBSearcher{}
	guidance := AttachRelevantDecisions(
		context.Background(),
		PatternGuidance{Guidance: "base guidance"},
		searcher,
		"proj-1",
		"the and for create update use this that",
	)

	if searcher.calls != 0 {
		t.Fatalf("search calls = %d, want 0", searcher.calls)
	}
	if len(guidance.RelevantDecisions) != 0 {
		t.Fatalf("relevant_decisions = %+v, want none", guidance.RelevantDecisions)
	}
}

func TestAttachRelevantDecisions_UsesSingleTokenizedQuery(t *testing.T) {
	searcher := &countingKBSearcher{}

	guidance := AttachRelevantDecisions(
		context.Background(),
		PatternGuidance{Guidance: "base guidance"},
		searcher,
		"proj-1",
		"Add cache invalidation",
		"Need cache updates for workers",
	)

	if searcher.calls != 1 {
		t.Fatalf("search calls = %d, want 1", searcher.calls)
	}
	if len(searcher.queries) != 1 {
		t.Fatalf("queries = %v, want 1 query", searcher.queries)
	}
	if got, want := searcher.queries[0], "cache invalidation updates workers"; got != want {
		t.Fatalf("query = %q, want %q", got, want)
	}
	if len(guidance.RelevantDecisions) != 1 {
		t.Fatalf("relevant_decisions = %+v, want 1 match", guidance.RelevantDecisions)
	}
}
