package app

import (
	"context"
	"log/slog"
	"slices"

	"wefthq.dev/weft/internal/plugin"
)

const helpDispatchDivergenceCode = "PLUGIN_TOOL_HELP_DISPATCH_DIVERGENCE"

func (a *App) warnHelpDispatchDivergence(logger *slog.Logger, divergence catalogHelpDivergence, serving ActiveBundleTool) {
	if !logger.Enabled(context.Background(), slog.LevelWarn) {
		return
	}
	if _, reported := a.helpDivergenceWarnings.Load(serving.Name); reported {
		return
	}
	skipped, ok := a.pluginManager.GetPlugin(divergence.Skipped.OwnerPlugin)
	if !ok {
		return
	}
	helpTool, ok := readHelpDeclaration(skipped.Discovered, serving.Name)
	if !ok {
		return
	}

	help := catalogSchemaProperties(helpTool.Schema, helpTool.ActionSchemas)
	dispatch := catalogSchemaProperties(serving.Schema, serving.ActionSchemas)
	missingFromDispatch := missingCatalogProperties(help, dispatch)
	missingFromHelp := missingCatalogProperties(dispatch, help)
	if len(missingFromDispatch)+len(missingFromHelp) == 0 {
		return
	}
	if _, reported := a.helpDivergenceWarnings.LoadOrStore(serving.Name, struct{}{}); reported {
		return
	}

	reason := "not_component_owner"
	switch divergence.Reason {
	case catalogFailed:
		reason = "failed"
	case catalogNotBooted:
		reason = "not_booted"
	case catalogProtocolOnly:
		reason = "protocol_only_ownership"
	}
	logger.Warn("plugin tool parameters differ between help and dispatch",
		"code", helpDispatchDivergenceCode,
		"tool", serving.Name,
		"skipped_plugin", divergence.Skipped.OwnerPlugin,
		"skipped_rank", divergence.Skipped.SourceRank,
		"skipped_source", skipped.Discovered.Source,
		"serving_plugin", serving.OwnerPlugin,
		"serving_rank", serving.SourceRank,
		"reason", reason,
		"missing_from_dispatch", missingFromDispatch,
		"missing_from_help", missingFromHelp)
}

func readHelpDeclaration(discovered plugin.DiscoveredPlugin, name string) (ActiveBundleTool, bool) {
	if discovered.Manifest == nil || discovered.Manifest.Bundle == nil {
		return ActiveBundleTool{}, false
	}
	for _, tool := range discovered.Manifest.Bundle.Tools {
		if tool.Name == name {
			return ProjectBundleToolForHelp(discovered, tool, nil)
		}
	}
	return ActiveBundleTool{}, false
}

type catalogProperty struct{ action, name string }

func catalogSchemaProperties(schema map[string]any, actions map[string]map[string]any) map[catalogProperty]bool {
	if len(actions) == 0 {
		actions = map[string]map[string]any{"": schema}
	}
	properties := make(map[catalogProperty]bool)
	for action, scoped := range actions {
		declared, _ := scoped["properties"].(map[string]any)
		for name := range declared {
			if name != "action" {
				properties[catalogProperty{action, name}] = true
			}
		}
	}
	return properties
}

// Keep schema property names so readers can distinguish them from CLI aliases.
func missingCatalogProperties(from, other map[catalogProperty]bool) []string {
	missing := []string{}
	for property := range from {
		if other[property] {
			continue
		}
		name := property.name
		if property.action != "" {
			name = property.action + "." + name
		}
		missing = append(missing, name)
	}
	slices.Sort(missing)
	return missing
}
