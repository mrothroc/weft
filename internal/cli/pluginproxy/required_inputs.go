package pluginproxy

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

type cliRequirements struct {
	contract mcp.ActionRequirements
	names    []string
}

func actionRequirementContract(tool app.ActiveBundleTool, action string) cliRequirements {
	if contract, ok := mcp.PluginActionRequirements(tool.Schema, action); ok {
		return cliRequirements{contract: contract}
	}
	// Direct proxy callers can supply a simple schema without discovery metadata.
	names := append(requiredProperties(tool.Schema), requiredProperties(actionFlagSchema(tool, action))...)
	slices.Sort(names)
	return cliRequirements{names: slices.Compact(names)}
}

func actionFlagSchema(tool app.ActiveBundleTool, action string) map[string]any {
	if scoped := tool.ActionSchemas[action]; scoped != nil {
		return scoped
	}
	return tool.Schema
}

func (r cliRequirements) markHelp(cmd *cobra.Command, bindings []flagBinding, positional string, bare bool) {
	hasJSON := slices.ContainsFunc(bindings, func(b flagBinding) bool { return b.kind == flagRawJSON })
	names := r.names
	if names == nil {
		names = r.contract.RequiredNames()
	}
	for _, name := range names {
		if name == "action" {
			continue
		}
		bindingIndex := slices.IndexFunc(bindings, func(b flagBinding) bool { return b.property == name && b.nestUnder == "" })
		if bindingIndex < 0 {
			cmd.Long += "\n\nRequired input " + requiredInputLabel(name)
			continue
		}
		binding := bindings[bindingIndex]
		var alternatives []string
		for _, alias := range binding.aliases {
			alternatives = append(alternatives, "--"+alias)
		}
		if name == positional {
			alternatives = append(alternatives, "positional argument")
		}
		if hasJSON {
			alternatives = append(alternatives, "input --json")
		}
		marker := " (required)"
		if len(alternatives) != 0 {
			marker = " (required, also accepted via " + strings.Join(alternatives, " or ") + ")"
		}
		flag := cmd.Flags().Lookup(binding.name)
		flag.Usage = strings.TrimSpace(flag.Usage + marker)
		if bare && !hasJSON {
			_ = cmd.MarkFlagRequired(binding.name)
		}
	}
	for _, description := range r.contract.AlternativeDescriptions(requiredInputLabel) {
		cmd.Long += "\n\nRequired inputs (" + description + ")"
	}
}

func requiredInputLabel(name string) string {
	return "--" + plugin.ToolCLIFlagName(name)
}

func (r cliRequirements) validate(inputs collectedInputs, bindings []flagBinding) error {
	legacyID, _ := inputs.arguments["id"].(string)
	var idProperty string
	if strings.TrimSpace(legacyID) != "" {
		for _, binding := range bindings {
			if binding.nestUnder == "" && slices.Contains(binding.aliases, "id") {
				idProperty = binding.property
				break
			}
		}
	}
	source := func(name string) string {
		origin := inputs.sources[name]
		if origin == "" && name == idProperty {
			return inputs.sources["id"]
		}
		return origin
	}
	for _, name := range r.names {
		if name != "action" && source(name) == "" {
			return fmt.Errorf("missing required input %s", requiredInputLabel(name))
		}
	}
	return r.contract.Validate(requiredInputLabel, source)
}

func refuseInvalidInputs(cmd *cobra.Command, tool app.ActiveBundleTool, err error) error {
	renderOODAError(cmd.ErrOrStderr(), "INVALID_PARAMS", err.Error(), map[string]any{
		"next_action": "check command flags and retry",
	}, tool.ServingIdentity)
	return commandFailed("INVALID_PARAMS", err.Error())
}
