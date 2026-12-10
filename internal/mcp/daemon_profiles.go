package mcp

import (
	"context"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

// profileEntry merges ExecutorInfo availability with ExecutorProfile capability data.
type profileEntry struct {
	Name          string   `json:"name"`
	Available     bool     `json:"available"`
	Provider      string   `json:"provider"`
	CostTier      string   `json:"cost_tier"`
	ContextWindow int      `json:"context_window"`
	Strengths     []string `json:"strengths"`
	Description   string   `json:"description"`
}

// profilesResult is the JSON response for the profiles action.
type profilesResult struct {
	Executors []profileEntry `json:"executors"`
}

// handleProfiles returns capability profiles for all registered executors,
// enabling the orchestrating LLM to make routing decisions.
func (t *DaemonTool) handleProfiles(_ context.Context, _ gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	infos := t.pool.registry.List()

	result := profilesResult{
		Executors: make([]profileEntry, len(infos)),
	}

	for i, info := range infos {
		entry := profileEntry{
			Name:      info.Name,
			Available: info.ActiveSessions < info.MaxConcurrent,
			CostTier:  info.CostTier,
		}
		if info.Profile != nil {
			entry.Provider = info.Profile.Provider
			entry.CostTier = info.Profile.CostTier
			entry.ContextWindow = info.Profile.ContextWindow
			entry.Strengths = info.Profile.Strengths
			entry.Description = info.Profile.Description
		}
		result.Executors[i] = entry
	}

	return JsonResult(result)
}
