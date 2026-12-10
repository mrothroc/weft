package mcp

import (
	"context"
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func (t *DaemonTool) handleRedispatch(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	service := t.dispatchService()
	snapshot, err := service.SnapshotConfig()
	if err != nil {
		return gomcp.NewToolResultError(err.Error()), nil
	}
	input := dispatch.RedispatchInput{}
	input.AdmissionKey, err = decodeAdmissionKey(req.Params.Arguments["admission_key"])
	if err != nil {
		return gomcp.NewToolResultError(err.Error()), nil
	}
	input.TaskID, _ = req.Params.Arguments["task_id"].(string)
	input.Model, _ = req.Params.Arguments["model"].(string)
	input.Executor, _ = req.Params.Arguments["executor"].(string)
	prepared, err := service.PrepareRedispatch(ctx, input, snapshot)
	if err != nil {
		if dispatch.DiagnoseAdmissionPolicy(err) != nil {
			return nil, err
		}
		return gomcp.NewToolResultError(err.Error()), nil
	}
	defer prepared.FinalizeSession(ctx)
	result, err := prepared.Submit(ctx)
	if err != nil {
		if result.RunID == "" {
			return gomcp.NewToolResultError(err.Error()), nil
		}
		response, renderErr := JsonResult(result)
		if renderErr != nil {
			return nil, renderErr
		}
		response.IsError = true
		return response, nil
	}
	return JsonResult(result)
}
