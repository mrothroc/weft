package design

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/gates/kbconstraint"
	review "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// capturingSearch records every (query, limit) pair the gate issues and
// returns no decisions.
type capturingSearch struct {
	queries []string
	limits  []int
}

func (c *capturingSearch) fn() kbconstraint.DecisionSearchFunc {
	return func(_ context.Context, query, _ string, limit int) ([]kbconstraint.DecisionSummary, error) {
		c.queries = append(c.queries, query)
		c.limits = append(c.limits, limit)
		return nil, nil
	}
}

func manyTermDoc() DesignInput {
	var words []string
	for i := 0; i < 30; i++ {
		words = append(words, fmt.Sprintf("uniqueterm%02d", i))
	}
	return DesignInput{
		TaskID: "t-1", ProjectID: "project",
		Document: map[string]interface{}{
			"problem_analysis": strings.Join(words, " "),
		},
	}
}

// TestKBConstraintGateUsesInjectedPolicyLimits verifies the gate reads BOTH
// the term cap and the per-term search limit from the injected
// KnowledgeResolutionPolicy — no hardcoded caps in Check.
func TestKBConstraintGateUsesInjectedPolicyLimits(t *testing.T) {
	search := &capturingSearch{}
	gate := NewKBConstraintGateWithPolicy(search.fn(), kbconstraint.KnowledgeResolutionPolicy{
		MaxQueryTerms:         3,
		DecisionsPerTermLimit: 9,
	})

	if _, err := gate.Check(context.Background(), manyTermDoc()); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(search.queries) != 3 {
		t.Fatalf("queries issued = %d, want 3 (MaxQueryTerms)", len(search.queries))
	}
	for i, limit := range search.limits {
		if limit != 9 {
			t.Fatalf("limits[%d] = %d, want 9 (DecisionsPerTermLimit)", i, limit)
		}
	}
}

// TestKBConstraintGateDefaultPolicyMatchesLegacyBehavior pins the default
// constructor to the previous hardcoded behavior: at most 10 terms, search
// limit 5 per term.
func TestKBConstraintGateDefaultPolicyMatchesLegacyBehavior(t *testing.T) {
	search := &capturingSearch{}
	gate := NewKBConstraintGate(search.fn())

	if _, err := gate.Check(context.Background(), manyTermDoc()); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(search.queries) != 10 {
		t.Fatalf("queries issued = %d, want 10 (default term cap)", len(search.queries))
	}
	for i, limit := range search.limits {
		if limit != 5 {
			t.Fatalf("limits[%d] = %d, want 5 (default per-term limit)", i, limit)
		}
	}
}

func TestKBConstraintGateNilSearchIsUnavailable(t *testing.T) {
	gate := NewKBConstraintGateWithPolicy(nil, kbconstraint.DefaultKnowledgeResolutionPolicy())
	findings, err := gate.Check(context.Background(), manyTermDoc())
	if err == nil || gate.ReasonFor(ConstraintCoverageDimension) != review.ReasonKBSearchUnavailable {
		t.Fatalf("missing search did not report inability: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("findings = %d, want 0", len(findings))
	}
}

func TestKBConstraintGateRefusesPartialSearch(t *testing.T) {
	lookupErr := fmt.Errorf("temporary lookup failure")
	for _, failingTerm := range []string{"ledger", "disposal"} {
		t.Run(failingTerm, func(t *testing.T) {
			gate := NewKBConstraintGate(func(_ context.Context, query, projectID string, _ int) ([]kbconstraint.DecisionSummary, error) {
				if projectID != "project-a" {
					t.Fatalf("project scope = %q", projectID)
				}
				if query == failingTerm {
					return nil, lookupErr
				}
				return []kbconstraint.DecisionSummary{{ID: "prior", Title: "Ledger disposal"}}, nil
			})
			input := DesignInput{ProjectID: "project-a", Document: map[string]any{"problem_analysis": "ledger disposal"}}
			if findings, err := gate.Check(t.Context(), input); !errors.Is(err, lookupErr) || len(findings) != 0 {
				t.Fatalf("partial lookup must be unavailable: findings=%+v error=%v", findings, err)
			}
		})
	}
}

func TestKBConstraintGateDeterministicNestedTermCap(t *testing.T) {
	sections := make(map[string]any)
	var want []string
	for i := 0; i < 15; i++ {
		term := fmt.Sprintf("term%02d", i)
		sections[term] = map[string]any{"text": term}
		if i < 10 {
			want = append(want, term)
		}
	}
	input := DesignInput{ProjectID: "project-a", Document: map[string]any{"problem_analysis": sections}}
	for i := 0; i < 8; i++ {
		search := &capturingSearch{}
		if _, err := NewKBConstraintGate(search.fn()).Check(t.Context(), input); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(search.queries, want) {
			t.Fatalf("queries = %v, want %v", search.queries, want)
		}
	}
}

func TestKBConstraintGateCoverageWeights(t *testing.T) {
	const coverage = "Constraint Coverage"
	input := DesignInput{ProjectID: "project-a", Document: map[string]any{"problem_analysis": "ledger disposal"}}
	without := func(name string) []review.Dimension {
		return slices.DeleteFunc(slices.Clone(DesignDimensions), func(d review.Dimension) bool { return d.Name == name })
	}
	for _, tc := range []struct {
		name string
		hits []kbconstraint.DecisionSummary
	}{
		{name: "zero hits"},
		{name: "addressed", hits: []kbconstraint.DecisionSummary{{ID: "decision", Title: "Ledger Disposal"}}},
		{name: "unaddressed", hits: []kbconstraint.DecisionSummary{{ID: "decision", Title: "Quarterly Archive Retention"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(dimensions []review.Dimension) *review.ReviewResult {
				t.Helper()
				kb := NewKBConstraintGate(func(context.Context, string, string, int) ([]kbconstraint.DecisionSummary, error) {
					return tc.hits, nil
				})
				pipeline := review.NewPipeline("local", dimensions, DefaultThreshold, NewStructuralGate(), NewSecurityHeuristicGate(), kb)
				result, err := pipeline.Run(t.Context(), input)
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			got := run(DesignDimensions)
			compare := func(name string) {
				t.Helper()
				ref := run(without(name))
				if got.Score != ref.Score || got.Disposition != ref.Disposition {
					t.Fatalf("no-hit %s changed score or disposition: %v / %v", name, got, ref)
				}
			}
			compare("Security")
			if len(tc.hits) == 0 {
				compare(coverage)
			} else if slices.ContainsFunc(got.Unevaluated, func(d review.UnevaluatedDimension) bool { return d.Name == coverage }) {
				t.Fatalf("hits did not evaluate coverage: %+v", got)
			}
		})
	}
}
