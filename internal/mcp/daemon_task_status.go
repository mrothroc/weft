package mcp

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/plugin"
)

// TaskStatusQuerier retrieves the execution status of a remote task.
// The protocol client routes to the selected daemon provider.
type TaskStatusQuerier interface {
	GetTaskStatus(ctx context.Context, taskID string) (*TaskStatusResult, error)
}

// TaskStatusResult is the result of querying a task's execution status.
type TaskStatusResult struct {
	TaskID             string            `json:"task_id"`
	Status             string            `json:"status"`
	Output             string            `json:"output,omitempty"`
	Reason             string            `json:"reason,omitempty"`
	CompletedAt        *time.Time        `json:"completed_at,omitempty"`
	WorkflowState      string            `json:"workflow_state,omitempty"`
	ProjectRoot        string            `json:"project_root,omitempty"`
	ProgressPercentage *int              `json:"progress_percentage,omitempty"`
	ProgressMessage    string            `json:"progress_message,omitempty"`
	Hint               string            `json:"hint,omitempty"`
	PatchAvailable     *bool             `json:"patch_available,omitempty"`
	PatchURI           string            `json:"patch_uri,omitempty"`
	DiffStats          string            `json:"diff_stats,omitempty"`
	PatchStat          string            `json:"patch_stat,omitempty"`
	GateEvaluations    []GateEvalSummary `json:"gate_evaluations,omitempty"`
}

// GateEvalSummary is a compact view of a gate evaluation for status responses.
type GateEvalSummary struct {
	GateName       string `json:"gate_name"`
	Attempt        int    `json:"attempt"`
	Passed         bool   `json:"passed"`
	ViolationCount int    `json:"violation_count"`
	GateReason     string `json:"gate_reason,omitempty"`
}

// GateEvalLister fetches gate evaluations for a task.
type GateEvalLister interface {
	ListGateEvaluations(ctx context.Context, taskID string) ([]GateEvalSummary, error)
}

// ReadTaskExecutionSnapshot projects a single execution status for task watch.
func ReadTaskExecutionSnapshot(ctx context.Context, taskID string, verbosity executor.Verbosity, status TaskStatusQuerier, gates GateEvalLister) (*TaskStatusResult, error) {
	if status == nil {
		return nil, fmt.Errorf("task status unavailable: no remote task status provider configured")
	}
	current, err := status.GetTaskStatus(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("failed to get task status for %s: %w", taskID, err)
	}
	if current == nil {
		return nil, fmt.Errorf("empty task status response for %s", taskID)
	}
	result := *current

	switch result.Status {
	case "queued":
		if result.ProjectRoot != "" {
			// The task carries a project_root routing label, so it can only be
			// picked up by a worker running in that target directory. Surface
			// the specific routing requirement so operators know where to look.
			result.Hint = fmt.Sprintf(
				"No worker with matching project_root (%s). "+
					"Verify a worker is running in the target directory. "+
					"Use `worker action=list view=execution` to see available workers.",
				result.ProjectRoot,
			)
		} else {
			result.Hint = "Task is queued but no worker has picked it up. " +
				"Check that a worker is running in the correct project directory " +
				"(project roots must match). Use: worker action=list view=execution"
		}
	case "leased":
		if result.WorkflowState != "" {
			result.Hint = fmt.Sprintf("Task is being executed by a worker. Current workflow state: %s", result.WorkflowState)
		} else {
			result.Hint = "Task is being executed by a worker."
		}
	}
	if result.PatchAvailable == nil {
		available := result.PatchURI != "" || result.DiffStats != "" || result.PatchStat != ""
		result.PatchAvailable = &available
	}
	if result.DiffStats == "" {
		result.DiffStats = result.PatchStat
	}

	// Enrich with gate evaluations for completed/failed workflow tasks.
	if gates != nil && (result.Status == "completed" || result.Status == "failed") {
		evals, err := gates.ListGateEvaluations(ctx, taskID)
		if err != nil {
			if plugin.IsDaemonRestartRequired(err) {
				return nil, err
			}
			slog.Debug("gate evaluation fetch failed", "task_id", taskID, "error", err)
		} else if len(evals) > 0 {
			result.GateEvaluations = evals
		}
	}

	// Respect verbosity: quiet mode omits the output field.
	if verbosity == executor.VerbosityQuiet {
		result.Output = ""
	}

	return &result, nil
}
