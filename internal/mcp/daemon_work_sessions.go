package mcp

import "wefthq.dev/weft/internal/daemon/dispatch"

func formatDispatchBlocked(r PrerequisiteResult) string { return dispatch.FormatDispatchBlocked(r) }

// Compatibility names for the dispatch-owned session identity family.
const (
	WorkSessionAgentEnqueue     = dispatch.WorkSessionAgentEnqueue
	WorkSessionAgentRedispatch  = dispatch.WorkSessionAgentRedispatch
	WorkSessionAgentWorker      = dispatch.WorkSessionAgentWorker
	WorkSessionSourceEnqueue    = dispatch.WorkSessionSourceEnqueue
	WorkSessionSourceRedispatch = dispatch.WorkSessionSourceRedispatch
	WorkSessionSourceWorker     = dispatch.WorkSessionSourceWorker
	WorkSessionExtraKey         = dispatch.WorkSessionExtraKey
)
