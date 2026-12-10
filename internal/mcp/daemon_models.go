package mcp

import (
	"context"
	"fmt"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

// AvailableModel describes a model that can be selected for cloud workers.
type AvailableModel struct {
	Name          string `json:"name"`
	ContextWindow int    `json:"context_window,omitempty"`
	CostTier      string `json:"cost_tier,omitempty"`
}

// AvailableModelLister returns the current cloud-worker model catalog.
type AvailableModelLister interface {
	ListModels(ctx context.Context) ([]AvailableModel, error)
}

type modelsResult struct {
	Models []AvailableModel `json:"models"`
	Count  int              `json:"count"`
}

// handleModels returns the available cloud-worker models from the configured
// backend model catalog.
func (t *DaemonTool) handleModels(ctx context.Context, _ gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	if t.dispatch.modelLister == nil {
		return gomcp.NewToolResultError("models unavailable: no model catalog configured"), nil
	}

	models, err := t.dispatch.modelLister.ListModels(ctx)
	if err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf("failed to list models: %v", err)), nil
	}

	return JsonResult(modelsResult{
		Models: models,
		Count:  len(models),
	})
}
