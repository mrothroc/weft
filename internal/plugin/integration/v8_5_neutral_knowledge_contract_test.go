package integration_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/knowledge"
)

type recipeKnowledgePlugin struct {
	next    int
	records []*knowledge.Decision
}

// capturingSearcher is the locally-defined composite this contract test
// actually exercises: capture a neutral knowledge record, then search it
// back. The host-side core/knowledge.Provider composite was removed once all
// fakes were confirmed off the single named contract (OWI-1 follow-up); this
// test now asserts the narrow role interfaces it depends on.
type capturingSearcher interface {
	knowledge.Searcher
	Capture(context.Context, knowledge.CaptureOp) (*knowledge.Decision, error)
}

var (
	_ knowledge.ContextReader = (*recipeKnowledgePlugin)(nil)
	_ knowledge.Searcher      = (*recipeKnowledgePlugin)(nil)
	_ capturingSearcher       = (*recipeKnowledgePlugin)(nil)
)

func (p *recipeKnowledgePlugin) Capture(_ context.Context, op knowledge.CaptureOp) (*knowledge.Decision, error) {
	p.next++
	now := time.Date(2026, 6, 1, 16, p.next, 0, 0, time.UTC)
	record := &knowledge.Decision{
		ID:          "recipe-decision-001",
		Subject:     op.Subject,
		Kind:        op.Kind,
		Title:       op.Title,
		Description: op.Description,
		Status:      knowledge.StatusApproved,
		Rationale:   op.Rationale,
		Source:      op.Source,
		Metadata:    op.Metadata,
		Annotations: map[string]any{"confidence": "tested"},
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	p.records = append(p.records, record)
	return record, nil
}

func (p *recipeKnowledgePlugin) Search(_ context.Context, op knowledge.SearchOp) (*knowledge.SearchResult, error) {
	items := make([]knowledge.SearchItem, 0, len(p.records))
	for _, record := range p.records {
		if op.Filters.Subject != "" && record.Subject != op.Filters.Subject {
			continue
		}
		if op.Filters.Kind != "" && record.Kind != op.Filters.Kind {
			continue
		}
		if !strings.Contains(strings.ToLower(record.Title+" "+record.Description), strings.ToLower(op.Query)) {
			continue
		}
		items = append(items, knowledge.SearchItem{
			ID:       record.ID,
			Subject:  record.Subject,
			Kind:     record.Kind,
			Title:    record.Title,
			Snippet:  record.Description,
			Metadata: record.Metadata,
		})
	}
	return &knowledge.SearchResult{Items: items, TotalCount: len(items), Query: op.Query}, nil
}

func (p *recipeKnowledgePlugin) Relate(context.Context, knowledge.RelateOp) (*knowledge.Relationship, error) {
	return nil, nil
}

func (p *recipeKnowledgePlugin) Context(context.Context, knowledge.ContextOp) (*knowledge.ContextResult, error) {
	return nil, nil
}

func (p *recipeKnowledgePlugin) History(context.Context, knowledge.HistoryOp) ([]knowledge.HistoryEntry, error) {
	return nil, nil
}

func TestV85KnowledgeProviderAcceptsNonSDLCSubjectAndMetadata(t *testing.T) {
	var provider capturingSearcher = &recipeKnowledgePlugin{}

	captured, err := provider.Capture(context.Background(), knowledge.CaptureOp{
		Subject:     "recipe:sourdough-country-loaf",
		Kind:        "ingredient-decision",
		Title:       "Prefer bread flour for structure",
		Description: "All-purpose flour produced weak shaping during bulk fermentation.",
		Rationale:   "Bread flour gives the loaf more extensibility and oven spring.",
		Source:      "test-kitchen",
		Metadata: map[string]any{
			"hydration": "78%",
			"batch":     "spring-menu",
		},
	})
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if captured.Subject != "recipe:sourdough-country-loaf" || captured.Kind != "ingredient-decision" {
		t.Fatalf("captured = %+v", captured)
	}
	if captured.Metadata["hydration"] != "78%" {
		t.Fatalf("metadata = %+v", captured.Metadata)
	}

	result, err := provider.Search(context.Background(), knowledge.SearchOp{
		Query: "bread flour",
		Filters: knowledge.SearchFilters{
			Subject: "recipe:sourdough-country-loaf",
			Kind:    "ingredient-decision",
		},
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if result.TotalCount != 1 {
		t.Fatalf("TotalCount = %d, want 1", result.TotalCount)
	}
	if got := result.Items[0].Metadata["batch"]; got != "spring-menu" {
		t.Fatalf("metadata batch = %v, want spring-menu", got)
	}
}
