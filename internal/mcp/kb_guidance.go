package mcp

import (
	"context"
	"strings"

	coreknowledge "wefthq.dev/weft/core/knowledge"
)

const relevantDecisionLimit = 2

// KBSearcher searches the KB for compact decision summaries relevant to a
// context string. MCP tools use this to enrich PatternGuidance at key decision
// points without depending on the full knowledge tool payload.
type KBSearcher interface {
	Search(ctx context.Context, query, subject string, limit int) ([]RelevantDecision, error)
}

type kbSearchAdapter struct {
	search coreknowledge.SearchFunc
}

// NewKBSearcher adapts the shared knowledge search function to the compact MCP
// guidance interface used by task/design response paths.
func NewKBSearcher(search coreknowledge.SearchFunc) KBSearcher {
	if search == nil {
		return nil
	}
	return kbSearchAdapter{search: search}
}

func (a kbSearchAdapter) Search(ctx context.Context, query, subject string, limit int) ([]RelevantDecision, error) {
	result, err := a.search(ctx, query, subject, limit)
	if err != nil || result == nil {
		return nil, err
	}

	decisions := make([]RelevantDecision, 0, len(result.Items))
	for _, item := range result.Items {
		rationale := strings.TrimSpace(item.Rationale)
		if rationale == "" {
			rationale = strings.TrimSpace(item.Snippet)
		}
		rationale = strings.Join(strings.Fields(rationale), " ")
		if item.Title == "" || rationale == "" {
			continue
		}
		decisions = append(decisions, RelevantDecision{
			Title:     item.Title,
			Rationale: rationale,
		})
	}
	return decisions, nil
}

// AttachRelevantDecisions enriches guidance with the top-N compact KB decisions
// matching tokenized context terms. If tokenization yields no useful terms or
// all searches return empty, guidance is returned unchanged.
func AttachRelevantDecisions(ctx context.Context, guidance PatternGuidance, searcher KBSearcher, subject string, texts ...string) PatternGuidance {
	if searcher == nil {
		return guidance
	}

	terms := extractRelevantDecisionTerms(strings.Join(texts, " "))
	if len(terms) == 0 {
		return guidance
	}

	query := strings.Join(terms, " ")
	matches, err := searcher.Search(ctx, query, subject, relevantDecisionLimit)
	if err != nil || len(matches) == 0 {
		return guidance
	}

	relevant := make([]RelevantDecision, 0, relevantDecisionLimit)
	seen := make(map[string]bool, len(matches))
	for _, match := range matches {
		key := match.Title + "\n" + match.Rationale
		if key == "\n" || seen[key] {
			continue
		}
		seen[key] = true
		relevant = append(relevant, match)
		if len(relevant) == relevantDecisionLimit {
			break
		}
	}
	if len(relevant) > 0 {
		guidance.RelevantDecisions = relevant
	}
	return guidance
}

func extractRelevantDecisionTerms(text string) []string {
	stop := map[string]bool{
		"the": true, "a": true, "an": true, "and": true, "or": true,
		"for": true, "in": true, "on": true, "to": true, "of": true,
		"is": true, "it": true, "be": true, "as": true, "at": true,
		"by": true, "from": true, "with": true, "that": true, "this": true,
		"not": true, "are": true, "was": true, "will": true, "can": true,
		"has": true, "had": true, "have": true, "do": true, "does": true,
		"all": true, "each": true, "every": true, "both": true,
		"implement": true, "create": true, "add": true, "new": true,
		"update": true, "delete": true, "remove": true, "set": true,
		"use": true, "using": true, "via": true, "into": true,
		"should": true, "must": true, "need": true, "needs": true,
		"which": true, "when": true, "where": true, "how": true,
		"also": true, "other": true, "more": true, "some": true,
	}

	words := strings.Fields(strings.ToLower(text))
	seen := make(map[string]bool)
	terms := make([]string, 0, len(words))

	for _, w := range words {
		w = strings.Trim(w, ".,;:!?()[]{}\"'`<>/")
		if len(w) < 3 || stop[w] || seen[w] {
			continue
		}
		seen[w] = true
		terms = append(terms, w)
	}

	if len(terms) > 10 {
		return terms[:10]
	}
	return terms
}
