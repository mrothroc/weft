package cli

import (
	"log/slog"
	"slices"

	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

var resolveCoreHelpDeclarations = app.CoreBundleToolDeclarations

// bootstrapEmbeddedProxyTools builds the pre-dispatch tree without starting
// plugins. For a tool or help invocation, use the full enabled inventory.
// An embedded fallback has no reliable ownership evidence for marked plugins.
func bootstrapEmbeddedProxyTools(argv []string) error {
	root := projectRoot()
	resolved, discoveryErr := config.Resolve(root)
	embedded, embeddedErr := plugin.DiscoverEmbedded()
	if embeddedErr != nil && len(embedded) == 0 {
		return embeddedErr
	}
	if discoveryErr == nil {
		disabled, err := plugin.ResolveDisabledSet(root, resolved.Config)
		if err != nil {
			return err
		}
		embedded = plugin.FilterEnabled(root, embedded, disabled)
		discoveryErr = embeddedErr
	}
	var tools []app.ActiveBundleTool
	discovered := false
	if discoveryErr == nil {
		command := resolveInvocation(rootCmd, argv)
		names := embeddedToolNames(embedded)
		// Probe declarations through Cobra without registering a command
		// before its publication has been admitted.
		if startupHelpRequested(command) || command.unresolvedHelp || slices.Contains(names, command.topName()) ||
			resolveDeclaredCommand(rootCmd, argv, names, true).top != nil {
			tools, discoveryErr = bootstrapProxyToolSet(root, resolved.Config)
			discovered = discoveryErr == nil
		}
	}
	if discoveryErr != nil {
		slog.Warn("bootstrap: plugin ownership could not be resolved; using eligible embedded declarations",
			"code", "CLI_PLUGIN_DISCOVERY_DEGRADED", "error", discoveryErr)
	}
	if !discovered {
		tools = collectBootstrapTools(embedded, nil)
	}

	// Register merges routes. Replace the previous projection so a command
	// from an ineligible source cannot survive into help or dispatch.
	pluginproxy.Reset(rootCmd)
	if err := pluginproxy.Register(rootCmd, tools); err != nil {
		return err
	}
	if startupHelpRequested(resolveInvocation(rootCmd, argv)) && hasLiveCatalogProject(root) {
		core, err := resolveCoreHelpDeclarations()
		if err != nil {
			return err
		}
		return pluginproxy.Register(rootCmd, app.DedupeActiveBundleToolsByOwnerRank(append(tools, core...)))
	}
	return nil
}

func bootstrapProxyToolSet(root string, resolved *config.Config) ([]app.ActiveBundleTool, error) {
	discovered, ownership, err := plugin.DiscoverPublicationInventory(root, resolved)
	if err != nil {
		return nil, err
	}
	return collectBootstrapTools(discovered, ownership), nil
}

func collectBootstrapTools(discovered []plugin.DiscoveredPlugin, ownership map[string]string) []app.ActiveBundleTool {
	var allTools []app.ActiveBundleTool
	for _, dp := range discovered {
		if dp.Manifest != nil && plugin.AdmitBundlePublication(dp.Manifest, ownership) {
			allTools = append(allTools, bootstrapToolsForDiscoveredPlugin(dp)...)
		}
	}
	return app.DedupeActiveBundleToolsByOwnerRank(allTools)
}

func bootstrapToolsForDiscoveredPlugin(dp plugin.DiscoveredPlugin) []app.ActiveBundleTool {
	manifest := dp.Manifest
	if manifest == nil || manifest.Bundle == nil {
		return nil
	}
	var out []app.ActiveBundleTool
	for _, declaration := range manifest.Bundle.Tools {
		if tool, ok := app.ProjectBundleToolForHelp(dp, declaration, slog.Default()); ok {
			out = append(out, tool)
		}
	}
	return out
}

// These names are for lookup-only Cobra probes. They carry no publication authority.
func embeddedToolNames(embedded []plugin.DiscoveredPlugin) []string {
	var names []string
	for _, dp := range embedded {
		if dp.Manifest.Bundle == nil {
			continue
		}
		for _, tool := range dp.Manifest.Bundle.Tools {
			names = append(names, tool.Name)
		}
	}
	return names
}
