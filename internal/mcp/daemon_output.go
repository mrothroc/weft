package mcp

import (
	"context"
	"fmt"
	"os"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

// handleOutput fetches the executor stdout/stderr from the C2 progress record
// and writes it to a temp file. The output is available for up to 1 hour after
// task completion (cloud storage TTL). Returns the file path so the caller can
// read it without blowing out context.
func (t *DaemonTool) handleOutput(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	if t.queue.statusQuerier == nil {
		return gomcp.NewToolResultError("output unavailable: no remote task status provider configured"), nil
	}

	taskID, _ := req.Params.Arguments["task_id"].(string)
	if taskID == "" {
		return gomcp.NewToolResultError("invalid: task_id is required for output action"), nil
	}

	status, err := t.queue.statusQuerier.GetTaskStatus(ctx, taskID)
	if err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf("failed to get task status for %s: %v", taskID, err)), nil
	}

	if status.Output == "" {
		return gomcp.NewToolResultError(fmt.Sprintf(
			"no output available for task %s (status: %s). Output expires 1 hour after completion.",
			taskID, status.Status,
		)), nil
	}

	// Write to temp file to avoid blowing out context.
	outFile, err := os.CreateTemp(os.TempDir(), fmt.Sprintf("weft-output-%s-*.log", taskID))
	if err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf("failed to write output file: %v", err)), nil
	}
	outPath := outFile.Name()
	if _, err := outFile.Write([]byte(status.Output)); err != nil {
		_ = outFile.Close()
		_ = os.Remove(outPath)
		return gomcp.NewToolResultError(fmt.Sprintf("failed to write output file: %v", err)), nil
	}
	if err := outFile.Close(); err != nil {
		_ = os.Remove(outPath)
		return gomcp.NewToolResultError(fmt.Sprintf("failed to write output file: %v", err)), nil
	}

	return JsonResult(map[string]any{
		"task_id": taskID,
		"status":  status.Status,
		"file":    outPath,
		"size":    len(status.Output),
		"hint":    fmt.Sprintf("Output written to %s. Use Read tool to inspect. Expires 1 hour after completion.", outPath),
	})
}
