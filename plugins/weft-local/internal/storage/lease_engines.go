package storage

import (
	"slices"
	"strings"
)

// NormalizeLeaseEngines snapshots registered names for exact acquisition
// matching. Blank entries grant nothing; nonblank names retain their spelling.
func NormalizeLeaseEngines(engines []string) []string {
	result := make([]string, 0, len(engines))
	for _, engine := range engines {
		if strings.TrimSpace(engine) != "" {
			result = append(result, engine)
		}
	}
	slices.Sort(result)
	return slices.Compact(result)
}
