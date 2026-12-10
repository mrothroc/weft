package scheduler

import (
	"sort"
	"testing"
)

// newScope is a test helper that builds a ScopeInfo with EligibleForWork==true
// and ResolvesDependents==false (open, not done).
func newScope(id string) ScopeInfo {
	return ScopeInfo{ID: id, EligibleForWork: true, ResolvesDependents: false}
}

// doneScope is a test helper for a scope that is resolved/terminal.
func doneScope(id string) ScopeInfo {
	return ScopeInfo{ID: id, EligibleForWork: false, ResolvesDependents: true}
}

func TestFrontierEmptyGraph(t *testing.T) {
	// No scopes, no deps => empty frontier
	got := ComputeScopeFrontier(nil, nil)
	if len(got) != 0 {
		t.Errorf("expected empty frontier, got %v", got)
	}
}

func TestFrontierNoDeps(t *testing.T) {
	// Scopes with no dependencies are all on the frontier (if eligible for work)
	scopes := []ScopeInfo{
		newScope("A"),
		newScope("B"),
	}
	got := ComputeScopeFrontier(scopes, nil)
	sort.Strings(got)
	want := []string{"A", "B"}
	if len(got) != len(want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestFrontierLinearChain(t *testing.T) {
	// A -> B -> C (C depends on B, B depends on A)
	// A is done => B is on frontier, C is not
	scopes := []ScopeInfo{
		doneScope("A"),
		newScope("B"),
		newScope("C"),
	}
	deps := []ScopeDep{
		{ScopeID: "B", DependsOnScopeID: "A"},
		{ScopeID: "C", DependsOnScopeID: "B"},
	}
	got := ComputeScopeFrontier(scopes, deps)
	if len(got) != 1 || got[0] != "B" {
		t.Errorf("expected [B], got %v", got)
	}
}

func TestFrontierLinearChainAllDone(t *testing.T) {
	// A -> B -> C, all done => empty frontier (nothing left to work on)
	scopes := []ScopeInfo{
		doneScope("A"),
		doneScope("B"),
		doneScope("C"),
	}
	deps := []ScopeDep{
		{ScopeID: "B", DependsOnScopeID: "A"},
		{ScopeID: "C", DependsOnScopeID: "B"},
	}
	got := ComputeScopeFrontier(scopes, deps)
	if len(got) != 0 {
		t.Errorf("expected empty frontier (all done), got %v", got)
	}
}

func TestFrontierDiamondDeps(t *testing.T) {
	// Diamond: D depends on B and C, B depends on A, C depends on A
	// A done => B and C on frontier
	scopes := []ScopeInfo{
		doneScope("A"),
		newScope("B"),
		newScope("C"),
		newScope("D"),
	}
	deps := []ScopeDep{
		{ScopeID: "B", DependsOnScopeID: "A"},
		{ScopeID: "C", DependsOnScopeID: "A"},
		{ScopeID: "D", DependsOnScopeID: "B"},
		{ScopeID: "D", DependsOnScopeID: "C"},
	}
	got := ComputeScopeFrontier(scopes, deps)
	sort.Strings(got)
	if len(got) != 2 || got[0] != "B" || got[1] != "C" {
		t.Errorf("expected [B, C], got %v", got)
	}
}

func TestFrontierDiamondAllDepsDone(t *testing.T) {
	// Diamond: D depends on B and C; A, B, C all done => D on frontier
	scopes := []ScopeInfo{
		doneScope("A"),
		doneScope("B"),
		doneScope("C"),
		newScope("D"),
	}
	deps := []ScopeDep{
		{ScopeID: "B", DependsOnScopeID: "A"},
		{ScopeID: "C", DependsOnScopeID: "A"},
		{ScopeID: "D", DependsOnScopeID: "B"},
		{ScopeID: "D", DependsOnScopeID: "C"},
	}
	got := ComputeScopeFrontier(scopes, deps)
	if len(got) != 1 || got[0] != "D" {
		t.Errorf("expected [D], got %v", got)
	}
}

func TestFrontierCircularDeps(t *testing.T) {
	// A -> B -> A (cycle). Neither should be on the frontier.
	scopes := []ScopeInfo{
		newScope("A"),
		newScope("B"),
	}
	deps := []ScopeDep{
		{ScopeID: "A", DependsOnScopeID: "B"},
		{ScopeID: "B", DependsOnScopeID: "A"},
	}
	got := ComputeScopeFrontier(scopes, deps)
	if len(got) != 0 {
		t.Errorf("expected empty frontier for circular deps, got %v", got)
	}
}

func TestFrontierCircularDepsThreeWay(t *testing.T) {
	// A -> B -> C -> A (3-node cycle). None should be on the frontier.
	scopes := []ScopeInfo{
		newScope("A"),
		newScope("B"),
		newScope("C"),
	}
	deps := []ScopeDep{
		{ScopeID: "A", DependsOnScopeID: "C"},
		{ScopeID: "B", DependsOnScopeID: "A"},
		{ScopeID: "C", DependsOnScopeID: "B"},
	}
	got := ComputeScopeFrontier(scopes, deps)
	if len(got) != 0 {
		t.Errorf("expected empty frontier for 3-way cycle, got %v", got)
	}
}

func TestFrontierMixedWithCycle(t *testing.T) {
	// D (no deps, eligible) should be on frontier
	// A -> B -> A is a cycle, neither on frontier
	scopes := []ScopeInfo{
		newScope("A"),
		newScope("B"),
		newScope("D"),
	}
	deps := []ScopeDep{
		{ScopeID: "A", DependsOnScopeID: "B"},
		{ScopeID: "B", DependsOnScopeID: "A"},
	}
	got := ComputeScopeFrontier(scopes, deps)
	if len(got) != 1 || got[0] != "D" {
		t.Errorf("expected [D], got %v", got)
	}
}

func TestFrontierPartiallyDoneDeps(t *testing.T) {
	// C depends on A (done) and B (open)
	// C should NOT be on frontier since B is not done
	// B has no deps so B is on frontier
	scopes := []ScopeInfo{
		doneScope("A"),
		newScope("B"),
		newScope("C"),
	}
	deps := []ScopeDep{
		{ScopeID: "C", DependsOnScopeID: "A"},
		{ScopeID: "C", DependsOnScopeID: "B"},
	}
	got := ComputeScopeFrontier(scopes, deps)
	if len(got) != 1 || got[0] != "B" {
		t.Errorf("expected [B], got %v", got)
	}
}

func TestFrontierBothTerminalFlagsResolveDependents(t *testing.T) {
	// A scope with only ResolvesDependents==true (EligibleForWork==false)
	// should count as done for dependency purposes.
	scopes := []ScopeInfo{
		{ID: "A", EligibleForWork: false, ResolvesDependents: true},
		newScope("B"),
	}
	deps := []ScopeDep{
		{ScopeID: "B", DependsOnScopeID: "A"},
	}
	got := ComputeScopeFrontier(scopes, deps)
	if len(got) != 1 || got[0] != "B" {
		t.Errorf("expected [B] when dep is resolved, got %v", got)
	}
}
