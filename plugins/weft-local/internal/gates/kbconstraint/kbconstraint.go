// Package kbconstraint contains shared helpers for checking design content
// against knowledge-base decisions.
package kbconstraint

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// DecisionSearchFunc searches the knowledge base for decisions matching a query.
// Returns summaries of relevant decisions. The implementation may use keyword
// search (local SQLite LIKE) or semantic search (cloud embeddings) depending
// on the deployment mode.
type DecisionSearchFunc func(ctx context.Context, query, projectID string, limit int) ([]DecisionSummary, error)

// DecisionSummary holds the fields the KB constraint gate needs from a decision.
type DecisionSummary struct {
	ID        string
	Title     string
	Rationale string
}

// ExtractDomainTerms splits text into significant terms for KB search,
// capped at the default policy's MaxQueryTerms. It filters out short words,
// common stop words, and duplicates. Callers with an injected
// KnowledgeResolutionPolicy should use policy.QueryTerms instead so the cap
// comes from the policy.
func ExtractDomainTerms(text string) []string {
	return extractDomainTerms(text, DefaultKnowledgeResolutionPolicy().MaxQueryTerms)
}

// extractDomainTerms is the shared implementation; maxTerms caps the result.
func extractDomainTerms(text string, maxTerms int) []string {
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
	var terms []string

	for _, w := range words {
		w = strings.Trim(w, ".,;:!?()[]{}\"'`<>/")
		if len(w) < 3 || stop[w] || seen[w] {
			continue
		}
		seen[w] = true
		terms = append(terms, w)
	}

	// Cap terms to avoid excessive KB queries (policy-supplied).
	if len(terms) > maxTerms {
		terms = terms[:maxTerms]
	}
	return terms
}

// MatchDecisionReference reports whether the title can be assessed and
// whether at least half its significant terms appear in the design.
func MatchDecisionReference(title, designLower string) (referenced, checkable bool) {
	titleWords := ExtractDomainTerms(title)
	if len(titleWords) == 0 {
		return false, false
	}
	matchCount := 0
	for _, w := range titleWords {
		if strings.Contains(designLower, w) {
			matchCount++
		}
	}
	return matchCount*2 >= len(titleWords), true
}

// FlattenValue converts a design section value to a string for text extraction.
func FlattenValue(v interface{}) string {
	if v == nil {
		return ""
	}
	switch val := v.(type) {
	case string:
		return val
	case map[string]interface{}:
		var parts []string
		// The term cap makes traversal order observable in decision search.
		for _, key := range slices.Sorted(maps.Keys(val)) {
			parts = append(parts, FlattenValue(val[key]))
		}
		return strings.Join(parts, " ")
	case []interface{}:
		var parts []string
		for _, sv := range val {
			parts = append(parts, FlattenValue(sv))
		}
		return strings.Join(parts, " ")
	default:
		return fmt.Sprintf("%v", val)
	}
}

// FlattenDocument flattens all design sections into a single string.
func FlattenDocument(doc map[string]interface{}) string {
	var parts []string
	for _, v := range doc {
		s := FlattenValue(v)
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

// TruncateStr returns s truncated to maxLen characters with "..." appended if needed.
func TruncateStr(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
