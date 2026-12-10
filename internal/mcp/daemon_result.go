package mcp

import (
	"context"
	"fmt"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/executor"
)

// PatchDownloadResult contains the downloaded patch content and metadata.
type PatchDownloadResult struct {
	// PatchContent is the raw patch bytes (unified diff format).
	PatchContent []byte

	// StatSummary is the output of `git apply --stat` on the patch.
	StatSummary string

	// PatchURI is the stable URI or object path for the downloaded patch.
	PatchURI string

	// ObjectPath is the object-store path the patch was downloaded from.
	ObjectPath string
}

// PatchDownloader downloads a result patch from cloud storage via signed URL.
// Implemented by an installed storage plugin; defined here as an interface so
// weft-core has no import dependency on object storage or that plugin.
type PatchDownloader interface {
	// Download retrieves the patch artifact for the given task.
	// Returns nil result with nil error when no patch exists (task produced no changes).
	Download(ctx context.Context, taskID string) (*PatchDownloadResult, error)
}

// resultResponse is the JSON response for the result action.
type resultResponse struct {
	TaskID             string `json:"task_id"`
	Status             string `json:"status"`
	Output             string `json:"output,omitempty"`
	Reason             string `json:"reason,omitempty"`
	CompletedAt        any    `json:"completed_at,omitempty"`
	WorkflowState      string `json:"workflow_state,omitempty"`
	ProgressMessage    string `json:"progress_message,omitempty"`
	ProgressPercentage *int   `json:"progress_percentage,omitempty"`
	Hint               string `json:"hint,omitempty"`
	PatchURI           string `json:"patch_uri,omitempty"`
	DiffStats          string `json:"diff_stats,omitempty"`
	PatchStat          string `json:"patch_stat,omitempty"`
	PatchContent       string `json:"patch_content,omitempty"`
	PatchSize          int    `json:"patch_size,omitempty"`
	PatchObject        string `json:"patch_object,omitempty"`
	PatchAvailable     *bool  `json:"patch_available,omitempty"`
	Message            string `json:"message,omitempty"`
}

// handleResult retrieves the output and patch from a completed cloud worker task.
// When a PatchDownloader is configured, it downloads the result.patch artifact
// from the object store via signed URL and includes the patch content and stat preview.
func (t *DaemonTool) handleResult(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	if t.queue.statusQuerier == nil {
		return gomcp.NewToolResultError("result unavailable: no remote task status provider configured"), nil
	}

	taskID, _ := req.Params.Arguments["task_id"].(string)
	if taskID == "" {
		return gomcp.NewToolResultError("invalid: task_id is required for result action"), nil
	}

	status, err := t.queue.statusQuerier.GetTaskStatus(ctx, taskID)
	if err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf("failed to get task result for %s: %v", taskID, err)), nil
	}

	if status.Status != "completed" && status.Status != "failed" && status.Status != "leased" {
		return gomcp.NewToolResultError(fmt.Sprintf(
			"task %s is not finished (status: %s). Use tasks action=get for task status or weft tasks watch to follow execution.",
			taskID, status.Status,
		)), nil
	}

	// Respect verbosity parameter for output filtering.
	verbosityStr, _ := req.Params.Arguments["verbosity"].(string)
	verbosity := executor.ParseVerbosity(verbosityStr)

	resp := resultResponse{
		TaskID:             taskID,
		Status:             status.Status,
		Reason:             status.Reason,
		WorkflowState:      status.WorkflowState,
		ProgressMessage:    status.ProgressMessage,
		ProgressPercentage: status.ProgressPercentage,
		Hint:               status.Hint,
		PatchAvailable:     status.PatchAvailable,
		PatchURI:           status.PatchURI,
		DiffStats:          status.DiffStats,
	}
	if resp.DiffStats == "" {
		resp.DiffStats = status.PatchStat
	}
	if resp.PatchAvailable == nil && (resp.PatchURI != "" || resp.DiffStats != "") {
		available := true
		resp.PatchAvailable = &available
	}
	if resp.PatchAvailable == nil {
		available := false
		resp.PatchAvailable = &available
	}
	if resp.PatchAvailable != nil && *resp.PatchAvailable && resp.Hint == "" {
		resp.Hint = fmt.Sprintf("Run daemon action=apply task_id=%s to apply the changes", taskID)
	}

	// Include output based on verbosity:
	//   default/verbose: include output
	//   quiet: omit output
	if verbosity != executor.VerbosityQuiet {
		resp.Output = status.Output
	}
	if status.CompletedAt != nil {
		resp.CompletedAt = status.CompletedAt
	}
	if status.Status == "leased" {
		resp.Message = "task still running; returning partial output"
		return JsonResult(resp)
	}

	// Attempt patch download if a downloader is configured.
	if t.result.patchDownloader != nil {
		patch, dlErr := t.result.patchDownloader.Download(ctx, taskID)
		if dlErr != nil {
			// Non-fatal: include the error as a message but still return status info.
			resp.Message = fmt.Sprintf("patch download failed: %v", dlErr)
		} else if patch == nil || len(patch.PatchContent) == 0 {
			available := false
			resp.PatchAvailable = &available
			resp.Message = "task produced no file changes (no patch artifact)"
		} else {
			available := true
			resp.PatchAvailable = &available
			resp.PatchContent = string(patch.PatchContent)
			resp.PatchSize = len(patch.PatchContent)
			resp.PatchStat = patch.StatSummary
			resp.DiffStats = patch.StatSummary
			resp.PatchURI = patch.PatchURI
			if resp.PatchURI == "" {
				resp.PatchURI = patch.ObjectPath
			}
			resp.PatchObject = patch.ObjectPath
			resp.Hint = fmt.Sprintf("Run daemon action=apply task_id=%s to apply the changes", taskID)
		}
	} else if resp.Status == "completed" {
		// No downloader — patch not available, but output and status are.
		resp.Message = ""
	}

	return JsonResult(resp)
}
