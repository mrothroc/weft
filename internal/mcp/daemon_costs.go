package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

// CostsQuerier fetches aggregated cost summaries from the active daemon plugin.
// The plugin owns the SDLC-table joins and returns the neutral
// daemonproto.CostsSummaryResult shape; the host only routes and renders it.
type CostsQuerier interface {
	GetCostsSummary(ctx context.Context, groupBy, groupID string, since time.Time) (json.RawMessage, error)
}

// handleCosts returns aggregated session-cost summaries grouped by executor,
// release, or project. It mirrors handleMetrics: parse the optional time window,
// route through the daemon component, and return the plugin's raw JSON verbatim.
func (t *DaemonTool) handleCosts(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	if t.observe.costsQuerier == nil {
		return gomcp.NewToolResultError("costs unavailable: no daemon component configured"), nil
	}

	groupBy, _ := req.Params.Arguments["group_by"].(string)
	if groupBy == "" {
		groupBy = "executor"
	}
	groupID, _ := req.Params.Arguments["group_id"].(string)

	// Parse the optional since window (e.g. "24h", "7d"). Unlike metrics, costs
	// default to no lower bound (all-time) — a cost report is cumulative, so a
	// silent default window would under-report older releases.
	var since time.Time
	if sinceStr, _ := req.Params.Arguments["since"].(string); sinceStr != "" {
		d, err := parseDuration(sinceStr)
		if err != nil {
			return gomcp.NewToolResultError(fmt.Sprintf("invalid since: %v", err)), nil
		}
		since = time.Now().Add(-d)
	}

	raw, err := t.observe.costsQuerier.GetCostsSummary(ctx, groupBy, groupID, since)
	if err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf("failed to fetch costs: %v", err)), nil
	}

	return gomcp.NewToolResultText(string(raw)), nil
}
