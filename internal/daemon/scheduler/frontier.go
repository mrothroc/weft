// Package scheduler provides algorithms for scope scheduling and dispatch.
package scheduler

// ScopeInfo holds the pre-computed frontier role fields for a single scope.
// Callers (plugin-side scope adapters) map domain-specific lifecycle state to
// these neutral booleans so the frontier algorithm carries no domain vocabulary.
type ScopeInfo struct {
	ID                 string
	EligibleForWork    bool // true if this scope still needs work done (not yet terminal)
	ResolvesDependents bool // true if this scope counts as "done" for blocking dependents
}

// ScopeDep represents a dependency edge: ScopeID depends on DependsOnScopeID.
type ScopeDep struct {
	ScopeID          string
	DependsOnScopeID string
}

// ComputeScopeFrontier returns the IDs of scopes that are eligible for work:
// their dependencies all have ResolvesDependents==true, and the scope itself
// has EligibleForWork==true. Scopes involved in dependency cycles are excluded.
//
// This is a pure function with no side effects or storage dependencies.
func ComputeScopeFrontier(scopes []ScopeInfo, deps []ScopeDep) []string {
	if len(scopes) == 0 {
		return nil
	}

	// Build lookup: ID -> ScopeInfo
	infoByID := make(map[string]ScopeInfo, len(scopes))
	for _, s := range scopes {
		infoByID[s.ID] = s
	}

	// Build adjacency list: for each scope, which scopes it depends on.
	dependsOn := make(map[string][]string)
	for _, d := range deps {
		dependsOn[d.ScopeID] = append(dependsOn[d.ScopeID], d.DependsOnScopeID)
	}

	// Detect cycles using Kahn's algorithm (topological sort via in-degree).
	// Build the graph of eligible scopes only, since resolved scopes are
	// already "done" and don't participate in ordering.
	inDegree := make(map[string]int)
	graph := make(map[string][]string) // dependsOnScopeID -> []scopeID (reverse edges)

	// Initialize in-degree for all eligible (non-resolved) scopes.
	for _, s := range scopes {
		if s.EligibleForWork {
			inDegree[s.ID] = 0
		}
	}

	// Count in-degrees from non-resolved dependencies.
	for _, d := range deps {
		// Only count edges where the dependent scope is eligible.
		if _, srcExists := inDegree[d.ScopeID]; !srcExists {
			continue // source is resolved/terminal, skip
		}
		dep, exists := infoByID[d.DependsOnScopeID]
		if !exists || dep.ResolvesDependents {
			continue // dependency is resolved or unknown, already satisfied
		}
		inDegree[d.ScopeID]++
		graph[d.DependsOnScopeID] = append(graph[d.DependsOnScopeID], d.ScopeID)
	}

	// Kahn's: start with nodes that have in-degree 0.
	queue := make([]string, 0)
	for id, deg := range inDegree {
		if deg == 0 {
			queue = append(queue, id)
		}
	}

	acyclic := make(map[string]bool) // nodes confirmed not in cycles
	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		acyclic[node] = true
		for _, neighbor := range graph[node] {
			inDegree[neighbor]--
			if inDegree[neighbor] == 0 {
				queue = append(queue, neighbor)
			}
		}
	}

	// A scope is on the frontier if:
	// 1. It is eligible for work (not yet resolved/terminal)
	// 2. It is not in a cycle (confirmed acyclic)
	// 3. All its dependencies have ResolvesDependents == true
	var frontier []string
	for _, s := range scopes {
		if !s.EligibleForWork {
			continue
		}
		if !acyclic[s.ID] {
			continue
		}
		allDepsMet := true
		for _, depID := range dependsOn[s.ID] {
			dep, exists := infoByID[depID]
			if !exists || !dep.ResolvesDependents {
				allDepsMet = false
				break
			}
		}
		if allDepsMet {
			frontier = append(frontier, s.ID)
		}
	}

	return frontier
}
