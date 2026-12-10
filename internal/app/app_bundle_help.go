package app

import (
	"encoding/json"
	"log/slog"
	"time"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// ProjectBundleToolForHelp projects a discovered declaration without booting
// its plugin. A nil logger suppresses bootstrap diagnostics for comparisons.
func ProjectBundleToolForHelp(dp plugin.DiscoveredPlugin, tool plugin.BundleTool, logger *slog.Logger) (ActiveBundleTool, bool) {
	schema := tool.Schema
	if schema == nil && tool.SchemaPath != "" && dp.ReadFile != nil {
		data, err := dp.ReadFile(tool.SchemaPath)
		if err != nil {
			if logger != nil {
				logger.Warn("bootstrap: tool schema unreadable; the tool is absent from the CLI flag surface",
					"code", "CLI_TOOL_SCHEMA_UNREADABLE",
					"plugin", dp.Manifest.Name, "tool", tool.Name, "path", tool.SchemaPath, "error", err)
			}
			return ActiveBundleTool{}, false
		}
		if err := json.Unmarshal(data, &schema); err != nil {
			if logger != nil {
				logger.Warn("bootstrap: tool schema unparseable; the tool is absent from the CLI flag surface",
					"code", "CLI_TOOL_SCHEMA_UNPARSEABLE",
					"plugin", dp.Manifest.Name, "tool", tool.Name, "path", tool.SchemaPath, "error", err)
			}
			return ActiveBundleTool{}, false
		}
	}
	if schema == nil {
		return ActiveBundleTool{}, false
	}
	flat, err := ValidateBundleToolSchema(tool.Description, schema)
	if err != nil {
		if logger != nil {
			logger.Error("invalid plugin tool schema",
				"plugin", dp.Manifest.Name, "tool", tool.Name, "path", tool.SchemaPath, "error", err)
		}
		return ActiveBundleTool{}, false
	}
	timeout, err := time.ParseDuration(tool.Timeout)
	if err != nil || timeout <= 0 {
		timeout = mcp.DefaultToolTimeout
	}
	component := tool.TargetComponent()
	return ActiveBundleTool{
		Name:            tool.Name,
		Description:     tool.Description,
		Schema:          flat,
		ActionSchemas:   mcp.ActionSchemasByName(schema),
		Component:       component,
		Timeout:         timeout,
		OwnerPlugin:     dp.Manifest.Name,
		ServingIdentity: plugin.ServingIdentityFromDiscovered(dp),
		SourceRank:      plugin.PluginSourceRank(dp.Source),
		PositionalID:    tool.PositionalID,
	}, true
}
