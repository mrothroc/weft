package mcp

import (
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// PluginProxyOption configures host-owned proxy behavior.
type PluginProxyOption func(*PluginProxyTool)

// WithServingIdentity binds provenance to the selected transport.
func WithServingIdentity(identity plugin.ServingPluginIdentity) PluginProxyOption {
	return func(t *PluginProxyTool) { t.servingIdentity = identity }
}

func stampServingPluginIdentity(result *gomcp.CallToolResult, identity plugin.ServingPluginIdentity) *gomcp.CallToolResult {
	if result == nil || identity.ID == "" {
		return result
	}
	stamped := *result
	stamped.Meta = make(map[string]any, len(result.Meta)+1)
	for key, value := range result.Meta {
		stamped.Meta[key] = value
	}
	stamped.Meta["serving_plugin"] = identity
	return &stamped
}

// WithCoreOwnedTool marks a host-owned proxy selected by the core source rank.
// Such a tool requires no plugin vocabulary, even though its transport shares
// the generic plugin tool envelope.
func WithCoreOwnedTool() PluginProxyOption { return func(t *PluginProxyTool) { t.coreOwned = true } }
