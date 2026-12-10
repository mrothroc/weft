package daemon

import "wefthq.dev/weft/internal/daemon/queuecontract"

// BuildHydrationContext copies selected work into the shared neutral hydrator input.
func BuildHydrationContext(item WorkItem) map[string]any {
	return queuecontract.BuildHydrationContext(item)
}
