package scheduler

import (
	"context"
	"fmt"
	"sync"
)

// ScopeChecker provides the storage queries needed for frontier re-evaluation.
// Implementations live in the plugin (e.g. SDLCScopeProvider's releaseScopeChecker),
// keeping all domain-specific lifecycle knowledge out of the generic host scheduler.
type ScopeChecker interface {
	// IsScopeComplete checks if all work items in a scope are finished.
	IsScopeComplete(ctx context.Context, scopeID string) (bool, error)
	// AdvanceScopeOnCompletion is called when all work in a scope is done.
	// Implementations may transition the scope to a terminal state.
	AdvanceScopeOnCompletion(ctx context.Context, scopeID string) error
	// GetAllScopes returns all scopes and their dependency edges for frontier computation.
	GetAllScopes(ctx context.Context) ([]ScopeInfo, []ScopeDep, error)
}

// FrontierTracker tracks the current frontier and incrementally updates it when
// work items complete. When an item completion causes its scope to become fully
// complete, the scope is advanced and the frontier is recomputed to find newly
// unblocked scopes.
type FrontierTracker struct {
	checker  ScopeChecker
	frontier []string // current frontier scope IDs
	mu       sync.Mutex
}

// NewFrontierTracker creates a FrontierTracker with an empty frontier.
// Call Recompute to initialize the frontier from storage.
func NewFrontierTracker(checker ScopeChecker) *FrontierTracker {
	return &FrontierTracker{checker: checker}
}

// OnItemComplete handles a work item completion event. It checks whether the
// item's scope is now fully complete. If so, it advances the scope and
// recomputes the frontier. Returns true if the frontier changed.
func (t *FrontierTracker) OnItemComplete(ctx context.Context, itemID, scopeID string) (frontierChanged bool, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	complete, err := t.checker.IsScopeComplete(ctx, scopeID)
	if err != nil {
		return false, fmt.Errorf("checking scope %s completeness: %w", scopeID, err)
	}

	if !complete {
		return false, nil
	}

	// Scope is complete — advance it.
	if err := t.checker.AdvanceScopeOnCompletion(ctx, scopeID); err != nil {
		return false, fmt.Errorf("advancing scope %s on completion: %w", scopeID, err)
	}

	// Recompute frontier with updated scope states.
	oldFrontier := t.frontier
	if err := t.recomputeLocked(ctx); err != nil {
		return false, err
	}

	return !stringSlicesEqual(oldFrontier, t.frontier), nil
}

// CurrentFrontier returns a copy of the current frontier scope IDs.
func (t *FrontierTracker) CurrentFrontier() []string {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.frontier == nil {
		return nil
	}
	out := make([]string, len(t.frontier))
	copy(out, t.frontier)
	return out
}

// Recompute performs a full frontier recomputation from storage.
func (t *FrontierTracker) Recompute(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.recomputeLocked(ctx)
}

// recomputeLocked fetches all scopes and deps, then recomputes the frontier.
// Caller must hold t.mu.
func (t *FrontierTracker) recomputeLocked(ctx context.Context) error {
	scopes, deps, err := t.checker.GetAllScopes(ctx)
	if err != nil {
		return fmt.Errorf("fetching scopes for frontier: %w", err)
	}
	t.frontier = ComputeScopeFrontier(scopes, deps)
	return nil
}

// stringSlicesEqual returns true if two string slices contain the same elements
// (order-independent).
func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	counts := make(map[string]int, len(a))
	for _, s := range a {
		counts[s]++
	}
	for _, s := range b {
		counts[s]--
		if counts[s] < 0 {
			return false
		}
	}
	return true
}
