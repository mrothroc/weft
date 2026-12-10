package scheduler

import "sort"

// WorkCandidate holds the pre-computed dispatch role fields for a single work item.
// Callers (plugin-side queue adapters) map domain-specific state to these neutral
// booleans so the selection algorithm carries no domain vocabulary.
type WorkCandidate struct {
	ID                 string
	ScopeID            string
	PriorityRank       int  // lower value = higher priority (0 = highest)
	Dispatchable       bool // true if this item is eligible for dispatch
	ResolvesDependents bool // true if this item's state counts as "done" for blocking deps
	LeaseHeld          bool // true if item is already claimed/leased
}

// WorkDep represents a dependency edge: ItemID depends on DependsOnItemID.
type WorkDep struct {
	ItemID          string
	DependsOnItemID string
}

// SelectWork returns the IDs of work items eligible for dispatch from frontier scopes,
// sorted by PriorityRank (ascending — lower rank = higher priority). An item is
// eligible if it:
//   - belongs to one of the given frontier scope IDs
//   - has Dispatchable == true
//   - has LeaseHeld == false
//   - has no unresolved blocking dependencies (all deps must have ResolvesDependents == true)
//
// This is a pure function with no side effects or storage dependencies.
func SelectWork(frontierScopeIDs []string, candidates []WorkCandidate, deps []WorkDep) []string {
	if len(frontierScopeIDs) == 0 || len(candidates) == 0 {
		return nil
	}

	// Build frontier scope set for O(1) lookup.
	frontierSet := make(map[string]bool, len(frontierScopeIDs))
	for _, id := range frontierScopeIDs {
		frontierSet[id] = true
	}

	// Build item resolve-role lookup for dependency resolution.
	resolvesByID := make(map[string]bool, len(candidates))
	for _, c := range candidates {
		resolvesByID[c.ID] = c.ResolvesDependents
	}

	// Build dependency adjacency: itemID -> list of items it depends on.
	dependsOn := make(map[string][]string)
	for _, d := range deps {
		dependsOn[d.ItemID] = append(dependsOn[d.ItemID], d.DependsOnItemID)
	}

	// Filter eligible candidates.
	type entry struct {
		id    string
		rank  int
		order int // original input order for stable sort
	}
	var eligible []entry

	for i, c := range candidates {
		// Must be in a frontier scope.
		if !frontierSet[c.ScopeID] {
			continue
		}
		// Must be dispatchable.
		if !c.Dispatchable {
			continue
		}
		// Must not be leased.
		if c.LeaseHeld {
			continue
		}
		// All dependencies must be resolved.
		blocked := false
		for _, depID := range dependsOn[c.ID] {
			resolves, exists := resolvesByID[depID]
			if !exists || !resolves {
				blocked = true
				break
			}
		}
		if blocked {
			continue
		}

		eligible = append(eligible, entry{
			id:    c.ID,
			rank:  c.PriorityRank,
			order: i,
		})
	}

	// Sort by priority rank (ascending), then by input order (stable).
	sort.SliceStable(eligible, func(i, j int) bool {
		return eligible[i].rank < eligible[j].rank
	})

	result := make([]string, len(eligible))
	for i, e := range eligible {
		result[i] = e.id
	}
	return result
}
