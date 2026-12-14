package pluginproxy

import (
	"fmt"
	"sort"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
)

const jsonOutputHelp = "Plugin JSON passthrough: docs/architecture/cli-json-output.md"

const helpOnlyAnnotation = "weft.help-only"

// IsHelpOnlyCommand reports whether a generated proxy parent only prints usage.
// Action handlers and existing host commands are never marked this way.
func IsHelpOnlyCommand(cmd *cobra.Command) bool {
	return cmd.Annotations[helpOnlyAnnotation] == "true"
}

// buildToolCommand constructs a cobra.Command tree for the plugin tool bt.
// The dispatch closures look up the live ActiveBundleTool entry from the
// shared proxy registry at command-execute time rather than capturing bt by
// value, so a second Register call (e.g. from PersistentPreRunE after the
// plugin manager has wired transports) can update the transport without
// rebuilding the cobra command tree.
func buildToolCommand(bt app.ActiveBundleTool) *cobra.Command {
	toolName := bt.Name
	// actionEnum derives the action list from the schema; compute it once and
	// reuse it for both the SilenceErrors decision and the actions loop below.
	actions := actionEnum(bt.Schema)
	cmd := &cobra.Command{
		Use:           toolName,
		Short:         bt.Description,
		SilenceUsage:  true,
		SilenceErrors: len(actions) == 0,
	}

	if len(actions) == 0 {
		cmd.Long = bt.Description + "\n\n" + jsonOutputHelp
		bindings := bindSchemaFlags(cmd, bt.Schema)
		outputFormat := registerProxyOutputFlag(cmd, false)
		requirements := cliRequirements{names: requiredProperties(bt.Schema)}
		requirements.markHelp(cmd, bindings, "", true)
		cmd.Args = cobra.NoArgs
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			if err := refuseBlockedTool(cmd, toolName); err != nil {
				return err
			}
			live := lookupTool(toolName)
			if live.Name == "" {
				live = bt
			}
			inputs, err := collectArguments(cmd, bindings, "")
			if err != nil {
				return refuseInvalidInputs(cmd, live, err)
			}
			if live.Transport != nil {
				if !sameBareShape(bt, live) {
					return refuseInvalidInputs(cmd, live, changedCommandShape(toolName))
				}
				if err := requirements.validate(inputs, bindings); err != nil {
					return refuseInvalidInputs(cmd, live, err)
				}
			}
			return dispatchWithOutputFormat(cmd, live, inputs.arguments, outputFormat)
		}
		return cmd
	}

	cmd.Annotations = map[string]string{helpOnlyAnnotation: "true"}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if err := RejectMCPSyntax(cmd.CommandPath(), args); err != nil {
			return err
		}
		return cmd.Help()
	}
	for _, action := range actions {
		action := action
		actionSchema := actionFlagSchema(bt, action)
		sub := &cobra.Command{
			Use:           action,
			Long:          bt.Description + "\n\n" + jsonOutputHelp,
			Short:         bt.Description,
			SilenceUsage:  true,
			SilenceErrors: true,
		}
		// UX preservation: legacy CLI subcommands accepted the
		// entity ID as a positional argument (e.g. `weft tasks update <id>
		// --status ...`). The plugin proxy auto-builds subcommands with
		// schema-driven flags, where the ID is `--id`. To keep operator
		// scripts working we accept a single optional positional arg and
		// bind it to the schema property that names the entity ID.
		//
		// An earlier change extended the picker beyond the canonical `id`
		// property; plugins whose ID is named differently (e.g.
		// `experiment_id`) declare it via BundleTool.positional_id in the
		// manifest. This keeps core proxy code free of any domain vocabulary
		// per the "core is a domain-neutral runner" invariant.
		//
		// Callers that prefer the explicit flag form (`--id <value>`) keep
		// working because flag-set args silently override the positional
		// bind.

		positionalProperty := pickPositionalIDProperty(actionSchema, bt.PositionalID, bt.Schema)
		bindings := bindSchemaFlags(sub, actionSchema)
		if toolName == "decisions" && action == "answer" && sub.Flags().Lookup("placement") == nil {
			sub.Flags().String("placement", "", "Resume a parked run on adhoc or pool (defaults to its original placement)")
		}
		requirements := actionRequirementContract(bt, action)
		requirements.markHelp(sub, bindings, positionalProperty, false)
		sub.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
			live := lookupActionTool(toolName, action)
			if live.Name == "" {
				live = bt
			}
			return refuseInvalidInputs(cmd, live, err)
		})
		if positionalProperty != "" {
			sub.Args = cobra.MaximumNArgs(1)
		} else {
			sub.Args = cobra.NoArgs
		}
		if action == "list" {
			if flag := sub.Flags().Lookup("limit"); flag != nil {
				flag.Usage += ". " + listLimitHelp
			}
		}
		outputFormat := registerProxyOutputFlag(sub, action == "list")
		sub.RunE = func(cmd *cobra.Command, args []string) error {
			if err := refuseBlockedTool(cmd, toolName); err != nil {
				return err
			}
			live := lookupActionTool(toolName, action)
			if live.Name == "" {
				live = bt
			}
			inputs, err := collectArguments(cmd, bindings, action)
			if err != nil {
				return refuseInvalidInputs(cmd, live, err)
			}
			if positionalProperty != "" && len(args) == 1 {
				if _, alreadySet := inputs.arguments[positionalProperty]; !alreadySet {
					inputs.arguments[positionalProperty] = args[0]
					inputs.sources[positionalProperty] = "positional argument for " + requiredInputLabel(positionalProperty)
				}
			}
			if live.Transport != nil {
				if !sameActionShape(bt, live, action) {
					return refuseInvalidInputs(cmd, live, changedCommandShape(toolName+" "+action))
				}
				if err := requirements.validate(inputs, bindings); err != nil {
					return refuseInvalidInputs(cmd, live, err)
				}
			}
			if handled, err := tryContinuation(cmd, live, inputs.arguments); handled {
				return err
			}
			return dispatchWithOutputFormat(cmd, live, inputs.arguments, outputFormat)
		}
		cmd.AddCommand(sub)
	}
	return cmd
}

func dispatchWithOutputFormat(cmd *cobra.Command, bt app.ActiveBundleTool, arguments map[string]any, selector func() (pluginOutputView, error)) error {
	if selector == nil {
		return dispatch(cmd.Context(), bt, arguments, cmd.OutOrStdout(), cmd.ErrOrStderr())
	}
	view, err := selector()
	if err != nil {
		return refuseInvalidInputs(cmd, bt, err)
	}
	return dispatchRendered(cmd.Context(), bt, arguments, cmd.OutOrStdout(), cmd.ErrOrStderr(), view)
}

// buildToolParentCommand constructs only the top-level command for an action
// tool. Register uses this shell when it must attach host-owned static
// subcommands before planning plugin action children.
func buildToolParentCommand(bt app.ActiveBundleTool) *cobra.Command {
	if len(actionEnum(bt.Schema)) == 0 {
		return buildToolCommand(bt)
	}
	cmd := &cobra.Command{
		Use:           bt.Name,
		Short:         bt.Description,
		SilenceUsage:  true,
		SilenceErrors: false,
	}
	cmd.Annotations = map[string]string{helpOnlyAnnotation: "true"}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if err := RejectMCPSyntax(cmd.CommandPath(), args); err != nil {
			return err
		}
		return cmd.Help()
	}
	return cmd
}

// pickPositionalIDProperty returns the schema property name a CLI
// subcommand should bind a single positional argument to, or "" if no
// suitable property exists (in which case the subcommand stays
// cobra.NoArgs).
//
// Resolution order, applied across the primary schema then each fallback
// schema in order:
//
//  1. manifestOverride (the BundleTool.positional_id field on the plugin
//     manifest) wins when non-empty AND a schema declares that
//     property. This lets plugins whose ID is named differently than
//     `id` (e.g. `experiment_id`, `pipeline_id`) opt into positional
//     pass-through without core needing to know their vocabulary.
//
//  2. The canonical `id` property is the default when a schema surfaces
//     it literally. weft-local's SDLC schemas historically exposed `id`
//     at the flattened top level for get/update/delete actions.
//
//  3. Otherwise, the property that declares the GENERIC `id` alias token
//     via `x-weft-cli-aliases` is the positional target. When a schema
//     names its id property entity-qualified (e.g. `task_id`) and tags it
//     `"x-weft-cli-aliases": ["id"]`, that tag is the schema's own,
//     domain-neutral declaration that this property IS the id — so the
//     positional binds to it and `weft <tool> <action> <id>` keeps
//     working even though no bare `id` property exists. Core keys off the
//     generic literal "id" in the alias list, never off the domain name,
//     so this rule introduces no SDLC vocabulary into the proxy.
//
// The fallbacks parameter exists because action-scoped schemas only
// expose a single action's properties: an action whose wire field is not
// the canonical `id` (e.g. a claim action keyed on a differently named ID
// field) would otherwise lose positional pass-through. Passing the
// flattened tool schema as a fallback restores the historical behavior
// where positional binding resolved against the union of every action's
// properties. Resolution is still schema-driven and domain-neutral —
// core proxy code contains NO domain-named ID fallbacks.
func pickPositionalIDProperty(schema map[string]any, manifestOverride string, fallbacks ...map[string]any) string {
	for _, candidate := range append([]map[string]any{schema}, fallbacks...) {
		if id := positionalIDInSchema(candidate, manifestOverride); id != "" {
			return id
		}
	}
	return ""
}

func positionalIDInSchema(schema map[string]any, manifestOverride string) string {
	props := schemaProperties(schema)
	if props == nil {
		return ""
	}
	if manifestOverride != "" {
		if _, ok := props[manifestOverride]; ok {
			return manifestOverride
		}
		// Manifest declared a positional_id this schema doesn't expose
		// (typo, stale manifest, schema refactor, or an action-scoped view
		// that omits it). Fall through to the canonical-id default rather
		// than silently disabling positional pass-through.
	}
	if _, ok := props["id"]; ok {
		return "id"
	}
	if aliased := propertyAliasingID(props); aliased != "" {
		return aliased
	}
	return ""
}

// propertyAliasingID returns the name of the schema property that declares
// the generic `id` alias token via `x-weft-cli-aliases`, or "" if none.
// This is the domain-neutral seam that lets an entity-qualified id property
// (e.g. `task_id` tagged `x-weft-cli-aliases:["id"]`) serve as the
// positional-argument target without core learning any domain vocabulary —
// the only literal it matches is the generic "id" alias token.
//
// Schemas are expected to carry at most one id-aliasing property per
// action view; iteration is over sorted property names so the choice is
// deterministic even if a schema ever violates that expectation.
func propertyAliasingID(props map[string]any) string {
	names := make([]string, 0, len(props))
	for name := range props {
		if name != "id" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		def, _ := props[name].(map[string]any)
		for _, alias := range cliAliases(def) {
			if alias == "id" {
				return name
			}
		}
	}
	return ""
}

func changedCommandShape(command string) error {
	return fmt.Errorf("command inputs changed during startup, run weft %s --help and retry", command)
}

func actionEnum(schema map[string]any) []string {
	if names := mcp.PluginActionNames(schema); len(names) != 0 {
		return names
	}
	props := schemaProperties(schema)
	action, _ := props["action"].(map[string]any)
	raw, ok := action["enum"]
	if !ok {
		return nil
	}
	switch vals := raw.(type) {
	case []any:
		out := make([]string, 0, len(vals))
		for _, v := range vals {
			if s, ok := v.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		out := make([]string, 0, len(vals))
		for _, v := range vals {
			if v != "" {
				out = append(out, v)
			}
		}
		return out
	default:
		return nil
	}
}

// listLimitHelp is appended to a list action's --limit help. The CLI forwards
// --limit only when it is set, so the serving provider owns the page size; the
// sentence names no number so it cannot drift from any provider's default.
const listLimitHelp = "When omitted, the serving provider chooses the page size; if more rows exist, stderr names the next --offset."
