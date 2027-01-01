package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

// EnginesTool exposes engine-level observations. Its sole action, scorecard,
// returns the same ordered row array as `weft engines scorecard --output-format
// json`.
type EnginesTool struct {
	invoke DaemonInvoke
}

// NewEnginesTool creates the engines MCP tool backed by the daemon invoke seam.
func NewEnginesTool(invoke DaemonInvoke) *EnginesTool {
	return &EnginesTool{invoke: invoke}
}

// Definition returns the MCP tool schema for the engines tool.
func (t *EnginesTool) Definition() gomcp.Tool {
	return gomcp.NewTool("engines",
		gomcp.WithDescription("Inspect engine performance from local gate-evaluation history. Use `action=scorecard project_id=<id>` to return one row per engine, model, effort and gate with evaluations, first_attempt_pass_rate, omega and stable, ordered by engine, model, effort and gate. The optional since window accepts RFC3339, a positive duration such as 24h, or whole days such as 7d (default 30d)."),
		gomcp.WithString("action",
			gomcp.Required(),
			gomcp.Description("Operation to perform"),
			gomcp.Enum("scorecard"),
		),
		gomcp.WithString("project_id",
			gomcp.Required(),
			gomcp.Description("Project whose local gate-evaluation history to read."),
		),
		gomcp.WithString("since",
			gomcp.Description("Optional window lower bound: RFC3339, a positive duration such as 24h, or whole days such as 7d. Defaults to 30d."),
		),
	)
}

// Handle executes an engines action.
func (t *EnginesTool) Handle(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	action := strings.TrimSpace(StringArg(req.Params.Arguments, "action"))
	if action != "scorecard" {
		return gomcp.NewToolResultError(fmt.Sprintf("unknown action: %q (expected \"scorecard\")", action)), nil
	}
	projectID := strings.TrimSpace(StringArg(req.Params.Arguments, "project_id"))
	if projectID == "" {
		return gomcp.NewToolResultError("project_id is required for engines action=scorecard"), nil
	}
	since := StringArg(req.Params.Arguments, "since")
	if err := ValidateScorecardSince(since); err != nil {
		return gomcp.NewToolResultError(err.Error()), nil
	}
	rows, err := QueryEngineScorecard(ctx, t.invoke, projectID, since)
	if err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf("engines scorecard: %v", err)), nil
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return nil, fmt.Errorf("marshal engine scorecard: %w", err)
	}
	return gomcp.NewToolResultText(string(raw)), nil
}
