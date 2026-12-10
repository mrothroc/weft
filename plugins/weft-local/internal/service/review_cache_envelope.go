package service

import pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"

// ReviewCacheEnvelope is the internal review-result cache shape.
// It intentionally contains only pipeline DTOs so internal/service never
// depends on MCP/cache wire adapters.
type ReviewCacheEnvelope struct {
	Status   string
	Findings []pluginreview.Finding
}
