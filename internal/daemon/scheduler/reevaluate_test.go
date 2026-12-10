package scheduler

import (
	"context"
	"fmt"
	"sort"
	"testing"
)

// mockScopeChecker implements ScopeChecker for tests.
type mockScopeChecker struct {
	// completeScopes tracks which scopes are considered complete (all work done).
	completeScopes map[string]bool
	// advancedScopes tracks which scopes had AdvanceScopeOnCompletion called.
	advancedScopes map[string]bool
	// scopes and deps for frontier computation.
	scopes []ScopeInfo
	deps   []ScopeDep
	// error injection
	isCompleteErr   error
	advanceErr      error
	getAllScopesErr error
}

func newMockScopeChecker() *mockScopeChecker {
	return &mockScopeChecker{
		completeScopes: make(map[string]bool),
		advancedScopes: make(map[string]bool),
	}
}

func (m *mockScopeChecker) IsScopeComplete(ctx context.Context, scopeID string) (bool, error) {
	if m.isCompleteErr != nil {
		return false, m.isCompleteErr
	}
	return m.completeScopes[scopeID], nil
}

func (m *mockScopeChecker) AdvanceScopeOnCompletion(ctx context.Context, scopeID string) error {
	if m.advanceErr != nil {
		return m.advanceErr
	}
	m.advancedScopes[scopeID] = true
	// Also update the scope in our scopes slice so frontier recompute sees it as done.
	for i := range m.scopes {
		if m.scopes[i].ID == scopeID {
			m.scopes[i].EligibleForWork = false
			m.scopes[i].ResolvesDependents = true
		}
	}
	return nil
}

func (m *mockScopeChecker) GetAllScopes(ctx context.Context) ([]ScopeInfo, []ScopeDep, error) {
	if m.getAllScopesErr != nil {
		return nil, nil, m.getAllScopesErr
	}
	return m.scopes, m.deps, nil
}

func sortedStrings(s []string) []string {
	out := make([]string, len(s))
	copy(out, s)
	sort.Strings(out)
	return out
}

func TestFrontierReevaluation(t *testing.T) {
	t.Run("item_completion_does_not_change_frontier_when_scope_incomplete", func(t *testing.T) {
		// Scope A has two items. Completing one doesn't complete the scope.
		// Frontier should remain [A].
		mc := newMockScopeChecker()
		mc.scopes = []ScopeInfo{
			{ID: "A", EligibleForWork: true, ResolvesDependents: false},
		}
		mc.completeScopes["A"] = false // scope not yet complete

		tr := NewFrontierTracker(mc)
		ctx := context.Background()

		// Set initial frontier
		if err := tr.Recompute(ctx); err != nil {
			t.Fatalf("Recompute: %v", err)
		}
		if got := tr.CurrentFrontier(); len(got) != 1 || got[0] != "A" {
			t.Fatalf("initial frontier = %v, want [A]", got)
		}

		changed, err := tr.OnItemComplete(ctx, "item-1", "A")
		if err != nil {
			t.Fatalf("OnItemComplete: %v", err)
		}
		if changed {
			t.Error("expected frontierChanged=false when scope is still incomplete")
		}
		if got := tr.CurrentFrontier(); len(got) != 1 || got[0] != "A" {
			t.Errorf("frontier = %v, want [A]", got)
		}
	})

	t.Run("item_completion_triggers_scope_check", func(t *testing.T) {
		// Scope A (eligible, no deps). Completing last item advances it.
		// Since A was the only scope, frontier becomes empty.
		mc := newMockScopeChecker()
		mc.scopes = []ScopeInfo{
			{ID: "A", EligibleForWork: true, ResolvesDependents: false},
		}
		mc.completeScopes["A"] = true // all work done

		tr := NewFrontierTracker(mc)
		ctx := context.Background()

		if err := tr.Recompute(ctx); err != nil {
			t.Fatalf("Recompute: %v", err)
		}

		changed, err := tr.OnItemComplete(ctx, "item-1", "A")
		if err != nil {
			t.Fatalf("OnItemComplete: %v", err)
		}
		// A gets advanced (resolved), frontier recomputed to empty
		if !changed {
			t.Error("expected frontierChanged=true when scope completes")
		}
		if !mc.advancedScopes["A"] {
			t.Error("expected scope A to have AdvanceScopeOnCompletion called")
		}
		if got := tr.CurrentFrontier(); len(got) != 0 {
			t.Errorf("frontier = %v, want []", got)
		}
	})

	t.Run("scope_completion_expands_frontier", func(t *testing.T) {
		// A -> B (B depends on A). A is eligible, B is eligible but blocked.
		// Completing A's last item should advance A and put B on frontier.
		mc := newMockScopeChecker()
		mc.scopes = []ScopeInfo{
			{ID: "A", EligibleForWork: true, ResolvesDependents: false},
			{ID: "B", EligibleForWork: true, ResolvesDependents: false},
		}
		mc.deps = []ScopeDep{
			{ScopeID: "B", DependsOnScopeID: "A"},
		}
		mc.completeScopes["A"] = true

		tr := NewFrontierTracker(mc)
		ctx := context.Background()

		if err := tr.Recompute(ctx); err != nil {
			t.Fatalf("Recompute: %v", err)
		}
		// Initially only A is on frontier (B blocked by A)
		if got := tr.CurrentFrontier(); len(got) != 1 || got[0] != "A" {
			t.Fatalf("initial frontier = %v, want [A]", got)
		}

		changed, err := tr.OnItemComplete(ctx, "item-1", "A")
		if err != nil {
			t.Fatalf("OnItemComplete: %v", err)
		}
		if !changed {
			t.Error("expected frontierChanged=true")
		}
		if !mc.advancedScopes["A"] {
			t.Error("expected scope A advanced")
		}
		if got := tr.CurrentFrontier(); len(got) != 1 || got[0] != "B" {
			t.Errorf("frontier = %v, want [B]", got)
		}
	})

	t.Run("partial_completion_does_not_expand_frontier_prematurely", func(t *testing.T) {
		// Diamond: A and B are eligible, C depends on both.
		// Completing A advances it, but C still blocked by B.
		mc := newMockScopeChecker()
		mc.scopes = []ScopeInfo{
			{ID: "A", EligibleForWork: true, ResolvesDependents: false},
			{ID: "B", EligibleForWork: true, ResolvesDependents: false},
			{ID: "C", EligibleForWork: true, ResolvesDependents: false},
		}
		mc.deps = []ScopeDep{
			{ScopeID: "C", DependsOnScopeID: "A"},
			{ScopeID: "C", DependsOnScopeID: "B"},
		}
		mc.completeScopes["A"] = true
		mc.completeScopes["B"] = false

		tr := NewFrontierTracker(mc)
		ctx := context.Background()

		if err := tr.Recompute(ctx); err != nil {
			t.Fatalf("Recompute: %v", err)
		}
		initial := sortedStrings(tr.CurrentFrontier())
		if len(initial) != 2 || initial[0] != "A" || initial[1] != "B" {
			t.Fatalf("initial frontier = %v, want [A, B]", initial)
		}

		changed, err := tr.OnItemComplete(ctx, "item-1", "A")
		if err != nil {
			t.Fatalf("OnItemComplete: %v", err)
		}
		// Frontier changed because A moved from eligible to resolved
		if !changed {
			t.Error("expected frontierChanged=true (A removed from frontier)")
		}
		// But C should NOT be on frontier yet — B is still open
		got := tr.CurrentFrontier()
		if len(got) != 1 || got[0] != "B" {
			t.Errorf("frontier = %v, want [B] (C still blocked)", got)
		}
	})

	t.Run("recompute_sets_frontier_from_scratch", func(t *testing.T) {
		mc := newMockScopeChecker()
		mc.scopes = []ScopeInfo{
			{ID: "X", EligibleForWork: false, ResolvesDependents: true},
			{ID: "Y", EligibleForWork: true, ResolvesDependents: false},
		}
		mc.deps = []ScopeDep{
			{ScopeID: "Y", DependsOnScopeID: "X"},
		}

		tr := NewFrontierTracker(mc)
		ctx := context.Background()

		if err := tr.Recompute(ctx); err != nil {
			t.Fatalf("Recompute: %v", err)
		}
		if got := tr.CurrentFrontier(); len(got) != 1 || got[0] != "Y" {
			t.Errorf("frontier = %v, want [Y]", got)
		}
	})

	t.Run("current_frontier_returns_copy", func(t *testing.T) {
		mc := newMockScopeChecker()
		mc.scopes = []ScopeInfo{
			{ID: "A", EligibleForWork: true, ResolvesDependents: false},
		}

		tr := NewFrontierTracker(mc)
		ctx := context.Background()
		if err := tr.Recompute(ctx); err != nil {
			t.Fatalf("Recompute: %v", err)
		}

		got := tr.CurrentFrontier()
		got[0] = "mutated"
		if actual := tr.CurrentFrontier(); actual[0] == "mutated" {
			t.Error("CurrentFrontier should return a copy, not a reference to internal state")
		}
	})

	t.Run("error_from_IsScopeComplete_propagates", func(t *testing.T) {
		mc := newMockScopeChecker()
		mc.scopes = []ScopeInfo{{ID: "A", EligibleForWork: true, ResolvesDependents: false}}
		mc.isCompleteErr = fmt.Errorf("db error")

		tr := NewFrontierTracker(mc)
		ctx := context.Background()
		_ = tr.Recompute(ctx)

		_, err := tr.OnItemComplete(ctx, "i1", "A")
		if err == nil {
			t.Error("expected error from IsScopeComplete to propagate")
		}
	})

	t.Run("error_from_AdvanceScopeOnCompletion_propagates", func(t *testing.T) {
		mc := newMockScopeChecker()
		mc.scopes = []ScopeInfo{{ID: "A", EligibleForWork: true, ResolvesDependents: false}}
		mc.completeScopes["A"] = true
		mc.advanceErr = fmt.Errorf("advance error")

		tr := NewFrontierTracker(mc)
		ctx := context.Background()
		_ = tr.Recompute(ctx)

		_, err := tr.OnItemComplete(ctx, "i1", "A")
		if err == nil {
			t.Error("expected error from AdvanceScopeOnCompletion to propagate")
		}
	})

	t.Run("error_from_GetAllScopes_propagates", func(t *testing.T) {
		mc := newMockScopeChecker()
		mc.getAllScopesErr = fmt.Errorf("fetch error")

		tr := NewFrontierTracker(mc)
		ctx := context.Background()

		err := tr.Recompute(ctx)
		if err == nil {
			t.Error("expected error from GetAllScopes to propagate")
		}
	})
}
