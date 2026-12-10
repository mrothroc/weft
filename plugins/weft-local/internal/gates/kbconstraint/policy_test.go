package kbconstraint

import (
	"fmt"
	"strings"
	"testing"
)

func TestDefaultKnowledgeResolutionPolicy(t *testing.T) {
	p := DefaultKnowledgeResolutionPolicy()
	if p.MaxQueryTerms != 10 {
		t.Errorf("MaxQueryTerms = %d, want 10", p.MaxQueryTerms)
	}
	if p.DecisionsPerTermLimit != 5 {
		t.Errorf("DecisionsPerTermLimit = %d, want 5", p.DecisionsPerTermLimit)
	}
	if p.HumanDecisionLookupLimit != 3 {
		t.Errorf("HumanDecisionLookupLimit = %d, want 3", p.HumanDecisionLookupLimit)
	}
}

// TestKnowledgeResolutionPolicyNormalized maps non-positive fields to the
// defaults (fail-safe: a partially-populated policy never disables lookups
// or removes caps).
func TestKnowledgeResolutionPolicyNormalized(t *testing.T) {
	p := KnowledgeResolutionPolicy{MaxQueryTerms: -1, DecisionsPerTermLimit: 0, HumanDecisionLookupLimit: 7}.Normalized()
	if p.MaxQueryTerms != 10 {
		t.Errorf("MaxQueryTerms = %d, want default 10", p.MaxQueryTerms)
	}
	if p.DecisionsPerTermLimit != 5 {
		t.Errorf("DecisionsPerTermLimit = %d, want default 5", p.DecisionsPerTermLimit)
	}
	if p.HumanDecisionLookupLimit != 7 {
		t.Errorf("HumanDecisionLookupLimit = %d, want 7 (explicit value kept)", p.HumanDecisionLookupLimit)
	}
}

// TestQueryTermsHonorsMaxQueryTerms verifies the term cap comes from the
// policy rather than a hardcoded literal.
func TestQueryTermsHonorsMaxQueryTerms(t *testing.T) {
	var words []string
	for i := 0; i < 30; i++ {
		words = append(words, fmt.Sprintf("uniqueterm%02d", i))
	}
	text := strings.Join(words, " ")

	got := KnowledgeResolutionPolicy{MaxQueryTerms: 4}.QueryTerms(text)
	if len(got) != 4 {
		t.Fatalf("len(QueryTerms) = %d, want 4", len(got))
	}

	// Zero policy normalizes to the default cap of 10.
	got = KnowledgeResolutionPolicy{}.QueryTerms(text)
	if len(got) != 10 {
		t.Fatalf("len(QueryTerms) with zero policy = %d, want default 10", len(got))
	}
}

// TestExtractDomainTermsBackCompat pins the legacy helper to the default
// policy cap so existing callers (e.g. the title-reference heuristic in
// IsDecisionReferenced) keep byte-identical behavior.
func TestExtractDomainTermsBackCompat(t *testing.T) {
	var words []string
	for i := 0; i < 30; i++ {
		words = append(words, fmt.Sprintf("uniqueterm%02d", i))
	}
	got := ExtractDomainTerms(strings.Join(words, " "))
	if len(got) != 10 {
		t.Fatalf("len(ExtractDomainTerms) = %d, want 10 (default cap)", len(got))
	}
	// Stop words and short words still filtered.
	got = ExtractDomainTerms("the a an refactor refactor gateway")
	want := []string{"refactor", "gateway"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("ExtractDomainTerms = %v, want %v", got, want)
	}
}
