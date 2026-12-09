package app

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// admitToolCatalog snapshots routing facts and keeps live routes outside policy.
func admitToolCatalog(pm *plugin.PluginManager) ([]pluginToolCatalogInput, []ActiveBundleTool) {
	if pm == nil {
		return nil, nil
	}
	plugins, ownership, preferred, ready := pm.ToolPublicationSnapshot()
	var inputs []pluginToolCatalogInput
	var routes []ActiveBundleTool
	for _, mp := range plugins {
		if mp.Discovered.Manifest == nil || mp.Discovered.Manifest.Bundle == nil {
			continue
		}
		dp := mp.Discovered
		manifest := dp.Manifest
		ownsTools, ownsRuntime := pluginToolOwnership(manifest, ownership)
		preferredTools, _ := pluginToolOwnership(manifest, preferred)
		input := pluginToolCatalogInput{
			Name: manifest.Name, Path: dp.Dir, State: string(mp.State), TransportKind: manifest.Transport,
			SourceRank: plugin.PluginSourceRank(dp.Source), TransportPresent: mp.Transport != nil,
			OwnsComponent:              ownsTools,
			ProtocolOnlyOwnership:      ownsRuntime && !ownsTools || !ready && manifest.HasProtocolOnlyComponents(),
			PreferredComponentDeclarer: preferredTools,
		}
		for _, tool := range manifest.Bundle.Tools {
			input.Declarations = append(input.Declarations, catalogDeclaration{Name: tool.Name, SchemaPath: tool.SchemaPath})
		}
		if eligible, diagnostic := catalogPluginEligibility(input); eligible {
			if catalogRejectionAuthority(input) && (mp.State == plugin.StateFailed || !input.TransportPresent) {
				// A retained transport handle is not activation evidence. Failed
				// preferred declarations survive routing rollback as rejections,
				// never as callable routes. No schema is read on this path.
				input.Rejections = unavailableOwnerRejections(input)
			} else {
				path := ""
				if input.OwnsComponent {
					path = dp.Dir
				}
				admitted, rejections := selectBundleToolsWithRejections(manifest.Bundle, manifest.Name, path, input.SourceRank, dp.ReadFile, mp.Transport)
				for i := range admitted {
					admitted[i].ServingIdentity = plugin.ServingIdentityFromDiscovered(dp)
					admitted[i].Transport = pm.BindToolRuntimeContext(admitted[i].Transport, admitted[i].ServingIdentity)
				}
				input.Admitted = projectCatalogTools(admitted, len(routes))
				input.Rejections = rejections
				routes = append(routes, admitted...)
			}
		} else if diagnostic.DeclaredTools > 0 {
			// Keep skip diagnostics at their original point among admission logs.
			logCatalogDiagnostics([]catalogDiagnostic{diagnostic})
		}
		inputs = append(inputs, input)
	}
	return inputs, routes
}

// unavailableOwnerRejections records an unavailable owner's declarations without
// reading assets. A failed preferred declarer remains authoritative for rejection
// even when reconciliation removed its routing ownership and retained its handle.
func unavailableOwnerRejections(input pluginToolCatalogInput) []bundleToolRejection {
	if len(input.Declarations) == 0 {
		return nil
	}
	reason := fmt.Sprintf("plugin %s has no tool transport (state %s)", input.Name, input.State)
	if input.TransportPresent {
		reason = fmt.Sprintf("plugin %s failed to activate (state %s)", input.Name, input.State)
	}
	rejections := make([]bundleToolRejection, 0, len(input.Declarations))
	for _, declaration := range input.Declarations {
		rejections = append(rejections, bundleToolRejection{
			Name:       declaration.Name,
			PluginName: input.Name,
			PluginPath: input.Path,
			SourceRank: input.SourceRank,
			SchemaPath: declaration.SchemaPath,
			Reason:     reason,
			Kind:       BlockedByInactivePlugin,
		})
	}
	return rejections
}

// loadBundleTools creates proxy tools from a plugin bundle's tool declarations.
// Every declared tool is wired (no deployment-mode gate); duplicate tool names
// across plugins are resolved later by ownership + source rank.
func loadBundleTools(bundle *plugin.Bundle, pluginName string, readFile func(string) ([]byte, error), transport plugin.Transport) []mcp.Tool {
	return buildPluginProxyTools(selectBundleTools(bundle, pluginName, 0, readFile, transport))
}

func selectBundleTools(bundle *plugin.Bundle, pluginName string, sourceRank int, readFile func(string) ([]byte, error), transport plugin.Transport) []ActiveBundleTool {
	selected, _ := selectBundleToolsWithRejections(bundle, pluginName, "", sourceRank, readFile, transport)
	return selected
}

func selectBundleToolsWithRejections(bundle *plugin.Bundle, pluginName, pluginPath string, sourceRank int, readFile func(string) ([]byte, error), transport plugin.Transport) ([]ActiveBundleTool, []bundleToolRejection) {
	if len(bundle.Tools) == 0 || transport == nil {
		return nil, nil
	}
	var tools []ActiveBundleTool
	var rejections []bundleToolRejection
	for _, bt := range bundle.Tools {
		// Use inline schema or load from schema_path.
		schema := bt.Schema
		if schema == nil && bt.SchemaPath != "" && readFile != nil {
			schemaData, err := readFile(bt.SchemaPath)
			if err != nil {
				slog.Warn("failed to load tool schema",
					"plugin", pluginName,
					"tool", bt.Name,
					"path", bt.SchemaPath,
					"error", err)
				rejections = append(rejections, bundleToolRejection{
					Name:       bt.Name,
					PluginName: pluginName,
					PluginPath: pluginPath,
					SourceRank: sourceRank,
					SchemaPath: bt.SchemaPath,
					Reason:     err.Error(),
				})
				continue
			}
			if err := json.Unmarshal(schemaData, &schema); err != nil {
				slog.Warn("failed to parse tool schema",
					"plugin", pluginName,
					"tool", bt.Name,
					"error", err)
				rejections = append(rejections, bundleToolRejection{
					Name:       bt.Name,
					PluginName: pluginName,
					PluginPath: pluginPath,
					SourceRank: sourceRank,
					SchemaPath: bt.SchemaPath,
					Reason:     err.Error(),
				})
				continue
			}
		}
		if schema == nil {
			slog.Warn("tool has no schema",
				"plugin", pluginName,
				"tool", bt.Name)
			reason := "tool has no schema"
			if bt.SchemaPath != "" && readFile == nil {
				reason = "no plugin file reader"
			}
			rejections = append(rejections, bundleToolRejection{
				Name:       bt.Name,
				PluginName: pluginName,
				PluginPath: pluginPath,
				SourceRank: sourceRank,
				SchemaPath: bt.SchemaPath,
				Reason:     reason,
			})
			continue
		}

		flat, err := ValidateBundleToolSchema(bt.Description, schema)
		if err != nil {
			slog.Error("invalid plugin tool schema",
				"plugin", pluginName, "tool", bt.Name, "path", bt.SchemaPath, "error", err)
			rejections = append(rejections, bundleToolRejection{
				Name: bt.Name, PluginName: pluginName, PluginPath: pluginPath,
				SourceRank: sourceRank, SchemaPath: bt.SchemaPath, Reason: err.Error(),
			})
			continue
		}

		var timeout time.Duration
		if bt.Timeout != "" {
			if parsed, err := time.ParseDuration(bt.Timeout); err == nil {
				timeout = parsed
			}
		}
		if timeout <= 0 {
			timeout = mcp.DefaultToolTimeout
		}
		component := bt.TargetComponent()

		tools = append(tools, ActiveBundleTool{
			Name:          bt.Name,
			Description:   bt.Description,
			Schema:        flat,
			ActionSchemas: mcp.ActionSchemasByName(schema),
			Component:     component,
			Timeout:       timeout,
			OwnerPlugin:   pluginName,
			SourceRank:    sourceRank,
			Transport:     transport,
			PositionalID:  bt.PositionalID,
		})
		slog.Info("plugin bundle tool registered",
			"plugin", pluginName,
			"tool", bt.Name)
	}
	return tools, rejections
}

// ValidateBundleToolSchema returns the flattened schema after checking the
// property union and action descriptions used by live and bootstrap discovery.
func ValidateBundleToolSchema(description string, schema map[string]any) (map[string]any, error) {
	if err := plugin.ValidateToolArgumentPaths(schema, mcp.PluginActionNames(schema)); err != nil {
		return nil, err
	}
	flat := mcp.FlattenPluginSchema(schema)
	properties, _ := flat["properties"].(map[string]any)
	for property := range properties {
		if plugin.ToolCLIFlagName(property) == plugin.ListOutputFormatFlag {
			return nil, fmt.Errorf("tool schema property %q maps to host-reserved CLI flag --%s", property, plugin.ListOutputFormatFlag)
		}
	}
	if _, err := mcp.PluginToolDescription(description, flat); err != nil {
		return nil, fmt.Errorf("failed to render tool schema description: %w", err)
	}
	return flat, nil
}
