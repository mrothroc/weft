package app

import (
	"path/filepath"

	"wefthq.dev/weft/core/auth"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// initCoreMCPTools creates the core host MCP tools: config, auth, and docs.
//
// Deployment mode (basic/local/cloud) was retired: there is no mode-change
// reconciler. Login hot-reload is driven by AuthTool.SetOnLoginSuccess (wired
// by the App), and component ownership is resolved purely by source precedence.
func initCoreMCPTools(projectRoot string, resolved *config.ResolvedConfig, cfg *config.Config, authClient auth.Client, apiURL string, componentRouter *plugin.ComponentRouter, pluginMgr *plugin.PluginManager, capReg *capability.Registry, static ...[]plugin.DiscoveredPlugin) coreToolsResult {
	// Build a KeySet so the config tool accepts, tier-merges, and reports the
	// config keys declared by the active plugins. Discovery failure degrades to
	// host-keys-only so config management still works with a broken plugin.
	var pluginKeySet *config.KeySet
	if len(static) != 0 {
		pluginKeySet = config.NewKeySet(plugin.ConfigKeySpecs(static[0]))
	} else if discovered, discErr := plugin.DiscoverAllIncludingDisabled(projectRoot); discErr == nil {
		pluginKeySet = config.NewKeySet(plugin.ConfigKeySpecs(discovered))
	}
	configTool := mcp.NewConfigTool(resolved, projectRoot, pluginKeySet)

	// Auth tool is always registered; when authClient is nil, login returns
	// "not configured" but the tool is still discoverable.
	authTool := mcp.NewAuthTool(authClient, apiURL, resolved)
	authTool.SetComponentRouter(componentRouter)
	authTool.SetPluginManager(pluginMgr)
	authTool.SetCapabilityRegistry(capReg)

	docsOverrideDir := ""
	if projectRoot != "" {
		docsOverrideDir = filepath.Join(projectRoot, ".weft", "docs")
	}
	// Pass plugins_disabled into the DocsTool so list/get
	// requests filter out topics owned by disabled plugins (matched by
	// pluginOwners metadata in internal/mcp/docs/embed.go).
	docsTool := mcp.NewDocsToolWithDisabled(docsOverrideDir, plugin.DisabledSetFromConfig(cfg.PluginsDisabled))

	return coreToolsResult{
		configTool: configTool,
		authTool:   authTool,
		docsTool:   docsTool,
	}
}
