package scheduler

import (
	"testing"
)

// Neutral priority ranks used in tests — callers supply numeric ranks.
const (
	rankCritical = 0
	rankHigh     = 1
	rankMedium   = 2
	rankLow      = 3
)

// newCandidate is a test helper that builds a dispatchable, unleased WorkCandidate.
func newCandidate(id, scopeID string, rank int) WorkCandidate {
	return WorkCandidate{
		ID:                 id,
		ScopeID:            scopeID,
		PriorityRank:       rank,
		Dispatchable:       true,
		ResolvesDependents: false,
		LeaseHeld:          false,
	}
}

// newDone is a test helper that builds a done (resolved, non-dispatchable) WorkCandidate.
func newDone(id, scopeID string) WorkCandidate {
	return WorkCandidate{
		ID:                 id,
		ScopeID:            scopeID,
		Dispatchable:       false,
		ResolvesDependents: true,
	}
}

func TestSelectWorkEmpty(t *testing.T) {
	// No candidates => no results
	got := SelectWork([]string{"S1"}, nil, nil)
	if len(got) != 0 {
		t.Errorf("expected empty, got %v", got)
	}
}

func TestSelectWorkNoFrontierScopes(t *testing.T) {
	// Candidates exist but no frontier scopes => no results
	candidates := []WorkCandidate{
		newCandidate("T1", "S1", rankHigh),
	}
	got := SelectWork(nil, candidates, nil)
	if len(got) != 0 {
		t.Errorf("expected empty, got %v", got)
	}
}

func TestSelectWorkFiltersByFrontierScope(t *testing.T) {
	// Only candidates in frontier scopes are included
	candidates := []WorkCandidate{
		newCandidate("T1", "S1", rankHigh),
		newCandidate("T2", "S2", rankHigh),
		newCandidate("T3", "S3", rankHigh),
	}
	got := SelectWork([]string{"S1", "S3"}, candidates, nil)
	if len(got) != 2 {
		t.Fatalf("expected 2 candidates, got %v", got)
	}
	if got[0] != "T1" || got[1] != "T3" {
		t.Errorf("expected [T1, T3], got %v", got)
	}
}

func TestSelectWorkFiltersByDispatchable(t *testing.T) {
	// Only Dispatchable==true candidates are eligible
	candidates := []WorkCandidate{
		{ID: "T1", ScopeID: "S1", PriorityRank: rankMedium, Dispatchable: true},
		{ID: "T2", ScopeID: "S1", PriorityRank: rankMedium, Dispatchable: false},
		{ID: "T3", ScopeID: "S1", PriorityRank: rankMedium, Dispatchable: false, ResolvesDependents: true},
	}
	got := SelectWork([]string{"S1"}, candidates, nil)
	if len(got) != 1 {
		t.Fatalf("expected 1 candidate, got %v", got)
	}
	if got[0] != "T1" {
		t.Errorf("expected [T1], got %v", got)
	}
}

func TestSelectWorkSkipsLeasedCandidates(t *testing.T) {
	// LeaseHeld == true candidates are skipped even if Dispatchable
	candidates := []WorkCandidate{
		{ID: "T1", ScopeID: "S1", PriorityRank: rankHigh, Dispatchable: true, LeaseHeld: true},
		{ID: "T2", ScopeID: "S1", PriorityRank: rankHigh, Dispatchable: true, LeaseHeld: false},
	}
	got := SelectWork([]string{"S1"}, candidates, nil)
	if len(got) != 1 || got[0] != "T2" {
		t.Errorf("expected [T2], got %v", got)
	}
}

func TestSelectWorkRespectsDeps(t *testing.T) {
	// T2 depends on T1. T1 is not resolved => T2 excluded.
	candidates := []WorkCandidate{
		newCandidate("T1", "S1", rankHigh),
		newCandidate("T2", "S1", rankHigh),
	}
	deps := []WorkDep{
		{ItemID: "T2", DependsOnItemID: "T1"},
	}
	got := SelectWork([]string{"S1"}, candidates, deps)
	if len(got) != 1 || got[0] != "T1" {
		t.Errorf("expected [T1], got %v", got)
	}
}

func TestSelectWorkDepsResolvedUnblocks(t *testing.T) {
	// T2 depends on T1. T1 has ResolvesDependents==true => T2 is eligible.
	candidates := []WorkCandidate{
		newDone("T1", "S1"),
		newCandidate("T2", "S1", rankHigh),
	}
	deps := []WorkDep{
		{ItemID: "T2", DependsOnItemID: "T1"},
	}
	got := SelectWork([]string{"S1"}, candidates, deps)
	if len(got) != 1 || got[0] != "T2" {
		t.Errorf("expected [T2], got %v", got)
	}
}

func TestSelectWorkPartiallyBlocked(t *testing.T) {
	// T3 depends on T1 (resolved) and T2 (not resolved).
	// T2 is not resolved => T3 is blocked.
	candidates := []WorkCandidate{
		newDone("T1", "S1"),
		newCandidate("T2", "S1", rankHigh),
		newCandidate("T3", "S1", rankHigh),
	}
	deps := []WorkDep{
		{ItemID: "T3", DependsOnItemID: "T1"},
		{ItemID: "T3", DependsOnItemID: "T2"},
	}
	got := SelectWork([]string{"S1"}, candidates, deps)
	// T3 is blocked by T2; only T2 should be eligible
	if len(got) != 1 || got[0] != "T2" {
		t.Errorf("expected [T2], got %v", got)
	}
}

func TestSelectWorkPriorityOrdering(t *testing.T) {
	// Candidates should be returned in priority rank order (ascending)
	candidates := []WorkCandidate{
		newCandidate("T1", "S1", rankLow),
		newCandidate("T2", "S1", rankCritical),
		newCandidate("T3", "S1", rankMedium),
		newCandidate("T4", "S1", rankHigh),
	}
	got := SelectWork([]string{"S1"}, candidates, nil)
	if len(got) != 4 {
		t.Fatalf("expected 4 candidates, got %v", got)
	}
	want := []string{"T2", "T4", "T3", "T1"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d] = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}
}

func TestSelectWorkStableSortWithinPriority(t *testing.T) {
	// Within the same priority rank, input order is preserved (stable sort).
	candidates := []WorkCandidate{
		newCandidate("T1", "S1", rankHigh),
		newCandidate("T2", "S1", rankHigh),
		newCandidate("T3", "S1", rankHigh),
	}
	got := SelectWork([]string{"S1"}, candidates, nil)
	if len(got) != 3 {
		t.Fatalf("expected 3 candidates, got %v", got)
	}
	want := []string{"T1", "T2", "T3"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestSelectWorkCrossScopeDeps(t *testing.T) {
	// T2 (in S1) depends on T1 (in S2, not frontier).
	// T1 is not resolved => T2 is blocked.
	candidates := []WorkCandidate{
		{ID: "T1", ScopeID: "S2", Dispatchable: false, ResolvesDependents: false},
		newCandidate("T2", "S1", rankHigh),
	}
	deps := []WorkDep{
		{ItemID: "T2", DependsOnItemID: "T1"},
	}
	got := SelectWork([]string{"S1"}, candidates, deps)
	if len(got) != 0 {
		t.Errorf("expected empty (T2 blocked by T1 in non-frontier scope), got %v", got)
	}
}

func TestSelectWorkDepOnUnknownItem(t *testing.T) {
	// T1 depends on T99 which is not in the candidates list.
	// Unknown dep should be treated as unresolved (blocking).
	candidates := []WorkCandidate{
		newCandidate("T1", "S1", rankHigh),
	}
	deps := []WorkDep{
		{ItemID: "T1", DependsOnItemID: "T99"},
	}
	got := SelectWork([]string{"S1"}, candidates, deps)
	if len(got) != 0 {
		t.Errorf("expected empty (T1 blocked by unknown T99), got %v", got)
	}
}

func TestSelectWorkIntegration(t *testing.T) {
	// Realistic scenario: frontier has S1 and S2.
	// S1 has 3 items: T1 (done), T2 (high, dep resolved), T3 (medium, leased)
	// S2 has 2 items: T4 (low), T5 (critical)
	// S3 (not frontier) has T6 (critical)
	candidates := []WorkCandidate{
		newDone("T1", "S1"),
		{ID: "T2", ScopeID: "S1", PriorityRank: rankHigh, Dispatchable: true},
		{ID: "T3", ScopeID: "S1", PriorityRank: rankMedium, Dispatchable: true, LeaseHeld: true},
		{ID: "T4", ScopeID: "S2", PriorityRank: rankLow, Dispatchable: true},
		{ID: "T5", ScopeID: "S2", PriorityRank: rankCritical, Dispatchable: true},
		{ID: "T6", ScopeID: "S3", PriorityRank: rankCritical, Dispatchable: true},
	}
	deps := []WorkDep{
		{ItemID: "T2", DependsOnItemID: "T1"},
	}
	got := SelectWork([]string{"S1", "S2"}, candidates, deps)
	// Expected: T5 (rank 0), T2 (rank 1, dep resolved), T4 (rank 3)
	// Excluded: T1 (not dispatchable), T3 (leased), T6 (not in frontier)
	want := []string{"T5", "T2", "T4"}
	if len(got) != len(want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d] = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}
}
