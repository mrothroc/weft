package sqlite

import (
	"context"
	"fmt"
)

// neighborsFunc returns the IDs of nodes reachable via outgoing edges from the given node.
// It is used by hasCycle to query the dependency graph generically.
type neighborsFunc func(ctx context.Context, q querier, nodeID string) ([]string, error)

// hasCycle checks whether adding a directed edge from sourceID -> targetID
// would create a cycle in the dependency graph. It performs a BFS starting
// from targetID, following existing edges via the getNeighbors callback,
// to determine if sourceID is reachable from targetID. If so, adding the
// edge sourceID -> targetID would close a cycle.
//
// This function is generic and works for both task and release dependencies;
// the caller provides the appropriate getNeighbors function to query edges.
func hasCycle(ctx context.Context, q querier, sourceID, targetID string, getNeighbors neighborsFunc) (bool, error) {
	// BFS from targetID to see if we can reach sourceID.
	visited := map[string]bool{targetID: true}
	queue := []string{targetID}

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]

		neighbors, err := getNeighbors(ctx, q, current)
		if err != nil {
			return false, fmt.Errorf("querying neighbors of %s: %w", current, err)
		}

		for _, neighbor := range neighbors {
			if neighbor == sourceID {
				return true, nil // cycle detected
			}
			if !visited[neighbor] {
				visited[neighbor] = true
				queue = append(queue, neighbor)
			}
		}
	}

	return false, nil
}
