package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// CoreSourceRank is the source rank assigned to host-core-owned bundle tools.
// It sits ABOVE every plugin discovery rank (project=4 > user=3 > embedded=2 >
// bundled=1) so a core-owned tool wins DedupeActiveBundleToolsByOwnerRank
// against any plugin declaring the same tool name — this is how core takes
// authority for a tool (e.g. quest) that a lower-precedence plugin still
// declares. Domain-neutral: it is a rank integer with no SDLC vocabulary.
const CoreSourceRank = 100

// ActiveBundleTool is a plugin-owned command route selected for the current
// ownership snapshot and active mode.
//
// The entry carries the plugin discovery rank (project > user > embedded) so
// duplicate tool-name collisions across plugins can be resolved by
// DedupeActiveBundleToolsByOwnerRank before proxy construction.
type ActiveBundleTool struct {
	// Blocked identifies an unavailable route; consumers must refuse dispatch.
	Blocked *BlockedTool

	Name            string
	Description     string
	Schema          map[string]any
	ActionSchemas   map[string]map[string]any
	Component       string
	Timeout         time.Duration
	OwnerPlugin     string
	ServingIdentity plugin.ServingPluginIdentity
	SourceRank      int
	Transport       plugin.Transport
	// PositionalID names the schema property a CLI subcommand should bind a
	// single positional argument to. Empty means "fall back to the canonical
	// `id` property if the flattened schema declares it". Plumbed from the
	// plugin manifest's BundleTool.PositionalID so the proxy stays free of
	// domain vocabulary.
	PositionalID string
}

// BlockedToolKind selects the operator remedy for a blocked fallback. The zero
// value is a schema/asset rejection, so records built before the kind existed
// keep their exact meaning and error text.
type BlockedToolKind uint8

const (
	BlockedByAssetRejection BlockedToolKind = iota
	BlockedByInactivePlugin
)

// BlockedTool records why the selected fallback cannot evaluate this tool.
// A missing route is insufficient: captured CLI transports can remain callable,
// and their natural no-transport error otherwise loses even the tool name.
type BlockedTool struct {
	Tool, RejectedPlugin, RejectedPluginPath, ServingPlugin, SchemaPath, Reason string
	RejectedRank, ServingRank                                                   int
	// Kind selects the remedy in Remedy()/Error(); the zero value is the
	// schema/asset rejection, so existing records read exactly as before.
	Kind BlockedToolKind
}

const PrecedenceInversionCode = "PLUGIN_TOOL_PRECEDENCE_INVERSION"

// Remedy is the single source of the operator's next action for a blocked
// fallback: Error() appends it, and the CLI publishes it as next_action.
func (b *BlockedTool) Remedy() string {
	if b.Kind == BlockedByInactivePlugin {
		return "Fix the rejected plugin's activation (check its state and logs), then reload the plugin or restart the MCP session and retry."
	}
	return "Repair the rejected plugin's bundle assets, then retry the CLI command or reload the plugin/restart the MCP session."
}

func (b *BlockedTool) Error() string {
	return fmt.Sprintf("%s: tool %q unavailable: rejected plugin %q (rank %d, path %q), schema %q: %s; refusing fallback to serving plugin %q (rank %d). %s", PrecedenceInversionCode, b.Tool, b.RejectedPlugin, b.RejectedRank, b.RejectedPluginPath, b.SchemaPath, b.Reason, b.ServingPlugin, b.ServingRank, b.Remedy())
}

type blockedBundleTool struct{ blocked *BlockedTool }

func (t blockedBundleTool) Definition() gomcp.Tool {
	return gomcp.Tool{Name: t.blocked.Tool, Description: t.blocked.Error(), RawInputSchema: json.RawMessage(`{"type":"object","additionalProperties":true}`)}
}
func (t blockedBundleTool) Handle(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	return gomcp.NewToolResultError(t.blocked.Error()), nil
}

// bundleToolRejection records why a component-owning plugin's declared tool
// did not become an ActiveBundleTool. It is kept private because rejection
// provenance is an app catalog diagnostic, not part of the plugin API.
type bundleToolRejection struct {
	Name       string
	PluginName string
	PluginPath string
	SourceRank int
	SchemaPath string
	Reason     string
	Kind       BlockedToolKind
}

// loadPluginBundles reports bundle declarations and composes their tool routes.
// Documentation publication is an independent boot step.
func loadPluginBundles(pm *plugin.PluginManager, disabled []string, coreTools []ActiveBundleTool) []mcp.Tool {
	disabledSet := make(map[string]bool, len(disabled))
	for name := range plugin.DisabledSetFromConfig(disabled) {
		disabledSet[name] = true
	}

	for _, mp := range pm.AllPlugins() {
		manifest := mp.Discovered.Manifest
		if manifest == nil {
			continue
		}
		bundle := manifest.Bundle
		if bundle == nil {
			continue
		}

		pluginName := manifest.Name
		if disabledSet[pluginName] {
			slog.Info("plugin disabled, skipping bundle",
				"plugin", pluginName)
			continue
		}
		// Documentation is published separately by RegisterManagedPluginDocs;
		// this loop only reports the remaining bundle declarations.

		// Log bundle gates and executors for future wiring.
		if len(bundle.Gates) > 0 {
			for _, bg := range bundle.Gates {
				slog.Debug("plugin bundle gate declared",
					"plugin", pluginName,
					"gate", bg.Name,
					"type", bg.Type)
			}
		}
		if len(bundle.Executors) > 0 {
			for _, be := range bundle.Executors {
				slog.Debug("plugin bundle executor declared",
					"plugin", pluginName,
					"executor", be.Name,
					"adapter", be.Adapter)
			}
		}
	}

	return emitBundleToolCandidatesForPlugins(pm, disabledSet, coreTools)
}

// pluginToolOwnership distinguishes a tool-bearing binding from a plugin
// kept active solely for direct protocol calls.
func pluginToolOwnership(manifest *plugin.Manifest, ownership map[string]string) (tools, runtime bool) {
	return manifest.RetainedComponentKinds(ownership)
}

func mergeCoreBundleTools(selected, core []ActiveBundleTool) []ActiveBundleTool {
	if len(core) == 0 {
		return selected
	}
	out := make([]ActiveBundleTool, 0, len(selected)+len(core))
	out = append(out, selected...)
	out = append(out, core...)
	return out
}

// SelectActiveBundleTools returns admitted owner/last-resort routes before final
// disabled filtering, core merge, rank deduplication and precedence refusals.
func SelectActiveBundleTools(pm *plugin.PluginManager) []ActiveBundleTool {
	selected, _ := selectActiveBundleToolsWithRejections(pm)
	return selected
}

func selectActiveBundleToolsWithRejections(pm *plugin.PluginManager) ([]ActiveBundleTool, []bundleToolRejection) {
	inputs, routes := admitToolCatalog(pm)
	result := selectCatalogCandidates(inputs)
	logCatalogSelectionDiagnostics(result.Diagnostics)
	return attachCatalogCandidates(result.Candidates, routes), result.Rejections
}

func selectFinalBundleTools(pm *plugin.PluginManager, disabledSet map[string]bool, coreTools []ActiveBundleTool) []ActiveBundleTool {
	return selectFinalBundleToolsWithDiagnostics(pm, disabledSet, coreTools, nil)
}

func selectFinalBundleToolsWithDiagnostics(pm *plugin.PluginManager, disabledSet map[string]bool, coreTools []ActiveBundleTool, report func(catalogHelpDivergence, ActiveBundleTool)) []ActiveBundleTool {
	inputs, routes := admitToolCatalog(pm)
	core := projectCatalogTools(coreTools, len(routes))
	routes = append(routes, coreTools...)
	input := toolCatalogInput{Plugins: inputs, Core: core, Disabled: disabledSet}
	result := ToolCatalogDecision(input)
	logCatalogSelectionDiagnostics(result.Diagnostics)
	if report != nil {
		for _, divergence := range catalogHelpDivergences(input, result) {
			report(divergence, routes[divergence.Winner.Key])
		}
	}
	return attachCatalogSelections(result.Selected, routes)
}

func finalizeBundleTools(selected []ActiveBundleTool, rejections []bundleToolRejection, disabledSet map[string]bool, coreTools []ActiveBundleTool) []ActiveBundleTool {
	candidates := projectCatalogTools(selected, 0)
	core := projectCatalogTools(coreTools, len(selected))
	routes := mergeCoreBundleTools(selected, coreTools)
	decisions, diagnostics := finalizeCatalogTools(candidates, rejections, disabledSet, core)
	logCatalogDiagnostics(diagnostics)
	return attachCatalogSelections(decisions, routes)
}

// DedupeActiveBundleToolsByOwnerRank preserves input name order, chooses the
// unique highest rank, and drops same-rank collisions with an Error diagnostic.
func DedupeActiveBundleToolsByOwnerRank(tools []ActiveBundleTool) []ActiveBundleTool {
	selected, diagnostics := dedupeCatalogTools(projectCatalogTools(tools, 0))
	logCatalogDiagnostics(diagnostics)
	return attachCatalogCandidates(selected, tools)
}

func emitBundleToolCandidatesForPlugins(pm *plugin.PluginManager, disabledSet map[string]bool, coreTools []ActiveBundleTool) []mcp.Tool {
	return buildPluginProxyTools(selectFinalBundleTools(pm, disabledSet, coreTools))
}

// Tool refresh never invokes documentation publication or inventory discovery.
func loadOwnerGatedBundleTools(pm *plugin.PluginManager, coreTools []ActiveBundleTool) []mcp.Tool {
	return emitBundleToolCandidatesForPlugins(pm, nil, coreTools)
}

func projectCatalogTools(routes []ActiveBundleTool, offset int) []catalogTool {
	if routes == nil {
		return nil
	}
	tools := make([]catalogTool, 0, len(routes))
	for i, route := range routes {
		tools = append(tools, catalogTool{Key: offset + i, Name: route.Name, OwnerPlugin: route.OwnerPlugin, SourceRank: route.SourceRank, Blocked: route.Blocked != nil})
	}
	return tools
}

func attachCatalogCandidates(candidates []catalogTool, routes []ActiveBundleTool) []ActiveBundleTool {
	if candidates == nil {
		return nil
	}
	out := make([]ActiveBundleTool, 0, len(candidates))
	for _, candidate := range candidates {
		out = append(out, routes[candidate.Key])
	}
	return out
}

func attachCatalogSelections(selected []catalogSelection, routes []ActiveBundleTool) []ActiveBundleTool {
	if selected == nil {
		return nil
	}
	out := make([]ActiveBundleTool, 0, len(selected))
	for _, selection := range selected {
		route := routes[selection.Tool.Key]
		if selection.Blocked != nil {
			blocked := *selection.Blocked
			route.Blocked = &blocked
		}
		out = append(out, route)
	}
	return out
}

func bundleToolPrecedenceInversions(selected []ActiveBundleTool, rejections []bundleToolRejection) map[string]bundleToolRejection {
	return catalogPrecedenceInversions(projectCatalogTools(selected, 0), rejections)
}

func logBundleToolPrecedenceInversions(selected []ActiveBundleTool, rejections []bundleToolRejection) {
	tools := projectCatalogTools(selected, 0)
	logCatalogDiagnostics(catalogInversionDiagnostics(tools, catalogPrecedenceInversions(tools, rejections)))
}

func logCatalogSelectionDiagnostics(diagnostics []catalogDiagnostic) {
	for _, diagnostic := range diagnostics {
		// Eligibility skips were already emitted by admission, before later
		// plugins' schema reads. The decision still returns them as values.
		if diagnostic.Kind == catalogFailed || diagnostic.Kind == catalogNotBooted || diagnostic.Kind == catalogProtocolOnly {
			continue
		}
		logCatalogDiagnostics([]catalogDiagnostic{diagnostic})
	}
}

func logCatalogDiagnostics(diagnostics []catalogDiagnostic) {
	for _, d := range diagnostics {
		switch d.Kind {
		case catalogFailed:
			slog.Debug("plugin in failed state, skipping bundle.tools[]", "plugin", d.Plugin, "declared_tools", d.DeclaredTools)
		case catalogNotBooted:
			slog.Debug("plugin not booted, skipping last-resort bundle.tools[]", "plugin", d.Plugin, "state", d.State, "declared_tools", d.DeclaredTools)
		case catalogProtocolOnly:
			slog.Debug("plugin owns only protocol components, skipping bundle tools", "plugin", d.Plugin, "declared_tools", d.DeclaredTools)
		case catalogShadowed:
			slog.Debug("non-owning plugin's bundle tool shadowed by a component owner's declaration", "plugin", d.Plugin, "tool", d.Tool)
		case catalogLastResort:
			slog.Info("bundle tool provided by non-owning plugin (no component owner declares it)", "plugin", d.Plugin, "tool", d.Tool)
		case catalogCollision:
			slog.Error("MCP catalog dedup: same-rank tool-name conflict; both entries dropped", "tool", d.Tool, "rank", d.Rank, "plugins", d.Plugins)
		case catalogInversion:
			message := "plugin tool precedence inversion: lower-rank plugin is serving a tool whose higher-rank declaration was rejected"
			if d.Winner.Blocked {
				message = "plugin tool precedence inversion: refusing lower-rank fallback after higher-rank declaration was rejected"
			}
			r := d.Rejection
			slog.Error(message, "tool", d.Tool, "rejected_plugin", r.PluginName, "rejected_plugin_path", r.PluginPath, "rejected_rank", r.SourceRank, "schema_path", r.SchemaPath, "reason", r.Reason, "serving_plugin", d.Winner.OwnerPlugin, "serving_rank", d.Winner.SourceRank)
		}
	}
}
