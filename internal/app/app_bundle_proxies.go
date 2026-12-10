package app

import "wefthq.dev/weft/internal/mcp"

// buildPluginProxyTools constructs the selected MCP proxies, preserving core
// ownership and refusing blocked declarations before any plugin invocation.
func buildPluginProxyTools(selected []ActiveBundleTool) []mcp.Tool {
	if len(selected) == 0 {
		return nil
	}
	tools := make([]mcp.Tool, 0, len(selected))
	for _, bt := range selected {
		if bt.Blocked != nil {
			tools = append(tools, blockedBundleTool{bt.Blocked})
			continue
		}
		options := []mcp.PluginProxyOption{mcp.WithServingIdentity(bt.ServingIdentity)}
		if bt.SourceRank == CoreSourceRank {
			options = append(options, mcp.WithCoreOwnedTool())
		}
		tools = append(tools, mcp.NewPluginProxyTool(
			bt.Name,
			bt.Description,
			bt.Schema,
			bt.Transport,
			bt.Component,
			bt.Timeout,
			options...,
		))
	}
	return tools
}
