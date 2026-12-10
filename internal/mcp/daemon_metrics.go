package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

// MetricsQuerier fetches omega metrics from the C2 server.
type MetricsQuerier interface {
	GetOmegaMetrics(ctx context.Context, since time.Time) (json.RawMessage, error)
}

// handleMetrics returns omega-based engine capability metrics.
func (t *DaemonTool) handleMetrics(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	if t.observe.metricsQuerier == nil {
		return gomcp.NewToolResultError("metrics unavailable: no daemon metrics provider configured"), nil
	}

	// Parse optional since parameter (e.g. "24h", "7d", "30d").
	var since time.Time
	if sinceStr, _ := req.Params.Arguments["since"].(string); sinceStr != "" {
		d, err := parseDuration(sinceStr)
		if err != nil {
			return gomcp.NewToolResultError(fmt.Sprintf("invalid since: %v", err)), nil
		}
		since = time.Now().Add(-d)
	} else {
		// Default: 30 days.
		since = time.Now().Add(-30 * 24 * time.Hour)
	}

	raw, err := t.observe.metricsQuerier.GetOmegaMetrics(ctx, since)
	if err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf("failed to fetch metrics: %v", err)), nil
	}

	return gomcp.NewToolResultText(string(raw)), nil
}

// parseDuration parses human-friendly durations like "24h", "7d", "30d".
func parseDuration(s string) (time.Duration, error) {
	// Try standard Go duration first.
	if d, err := time.ParseDuration(s); err == nil {
		return d, nil
	}
	// Handle "Nd" shorthand for days.
	var days int
	if _, err := fmt.Sscanf(s, "%dd", &days); err == nil && days > 0 {
		return time.Duration(days) * 24 * time.Hour, nil
	}
	return 0, fmt.Errorf("cannot parse %q (use Go duration like '24h' or day shorthand like '7d')", s)
}
