package mcp

import (
	"context"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/readverb"
)

const NoProjectStoreGuidance = "Run from a weft project, or run weft init in the directory you want to use as a project."

func NoProjectStoreError(legacyHomeSelection bool, guidance ...string) *plugin.ProtocolError {
	next := NoProjectStoreGuidance
	if len(guidance) != 0 && guidance[0] != "" {
		next = guidance[0]
	}
	if legacyHomeSelection {
		next += " Remove WEFT_DB from the client's weft MCP entry and restart the client."
	}
	return &plugin.ProtocolError{
		Code: "NO_PROJECT_STORE", Message: "No project store is available.",
		Details: map[string]any{"next_action": next},
	}
}

// RefuseProjectTool keeps a discoverable tool definition without a callable provider.
func RefuseProjectTool(def gomcp.Tool, refusal *plugin.ProtocolError) Tool {
	return projectStoreRefusal{definition: def, refusal: refusal}
}

type projectStoreRefusal struct {
	definition gomcp.Tool
	refusal    *plugin.ProtocolError
}

func (t projectStoreRefusal) Definition() gomcp.Tool { return t.definition }

func (t projectStoreRefusal) Handle(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	return protocolErrorResult(t.refusal.Code, t.refusal.Message, t.refusal.Details), nil
}

// WithProjectWriteAdmission protects a project selected from an initially empty state directory.
func WithProjectWriteAdmission(tools []Tool, prepare func() error) []Tool {
	if prepare == nil {
		return tools
	}
	guarded := make([]Tool, 0, len(tools))
	for _, tool := range tools {
		guarded = append(guarded, projectWriteTool{Tool: tool, prepare: prepare})
	}
	return guarded
}

type projectWriteTool struct {
	Tool
	prepare func() error
}

// AcceptsInjectedArgument preserves the wrapped tool's policy through write admission.
func (t projectWriteTool) AcceptsInjectedArgument(action, name string) bool {
	policy, ok := t.Tool.(injectedArgumentPolicy)
	return ok && policy.AcceptsInjectedArgument(action, name)
}

func (t projectWriteTool) Handle(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	if !readverb.IsRead(StringArg(req.Params.Arguments, "action")) {
		if err := t.prepare(); err != nil {
			return protocolErrorResult("PROJECT_SCOPE_CHANGED", err.Error(), nil), nil
		}
	}
	return t.Tool.Handle(ctx, req)
}
