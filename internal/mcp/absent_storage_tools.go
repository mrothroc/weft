// MCP keeps typed call-time refusals for storage-dependent tools missing from the
// active catalog. Names come from plugin metadata, never host domain vocabulary;
// missing storage must not become an empty successful response.

package mcp

import (
	"context"
	"fmt"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"wefthq.dev/weft/internal/plugin"
)

// Retain call-time refusals for known plugin tools omitted from a core-only
// catalog. Tool names come from plugin metadata, never host domain literals.
// The list filter keeps those refusal handlers out of discovery.
func absentStorageTools(source func() []Tool, availability interface{ HasStorageProvider() bool }, vocab *plugin.PluginVocabularyMetadata) (func() []Tool, server.ToolFilterFunc) {
	// A live callback has no catalog revision to cache against. Re-enumerate
	// locally so ownership changes cannot leave refusal/discovery names stale.
	enumerate := func() []Tool {
		if source == nil {
			return nil
		}
		return source()
	}
	enriched := func() []Tool {
		tools := append([]Tool(nil), enumerate()...)
		if availability == nil || availability.HasStorageProvider() || vocab == nil {
			return tools
		}
		present := map[string]bool{}
		for _, tool := range tools {
			present[tool.Definition().Name] = true
		}
		for _, name := range vocab.DegradedToolNames {
			if !present[name] {
				tools = append(tools, absentStorageTool{name: name})
				present[name] = true
			}
		}
		return tools
	}
	filter := func(_ context.Context, tools []gomcp.Tool) []gomcp.Tool {
		if availability == nil || availability.HasStorageProvider() || vocab == nil {
			return tools
		}
		present := map[string]bool{}
		for _, tool := range enumerate() {
			present[tool.Definition().Name] = true
		}
		result := make([]gomcp.Tool, 0, len(tools))
		for _, tool := range tools {
			if present[tool.Name] {
				result = append(result, tool)
			}
		}
		return result
	}
	return enriched, filter
}

type absentStorageTool struct{ name string }

func (t absentStorageTool) Definition() gomcp.Tool { return gomcp.NewTool(t.name) }
func (t absentStorageTool) Handle(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	return protocolErrorResult("CAPABILITY_UNAVAILABLE", fmt.Sprintf("tool %q requires the missing storage capability", t.name), map[string]any{"missing_capability": "storage"}), nil
}
