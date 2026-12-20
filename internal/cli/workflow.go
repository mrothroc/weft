package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/plugin"
)

func init() {
	workflowShowCmd.Flags().Bool("project", false,
		"Empty declarative gate bodies for tier-1 project authoring (.weft/process.yaml). "+
			"Omits non-empty stochastic and other gate configuration from tier-2 workflows.")
	workflowResetCmd.Flags().Bool("force", false, "overwrite without confirmation")

	workflowCmd.AddCommand(workflowShowCmd)
	workflowCmd.AddCommand(workflowResetCmd)
	rootCmd.AddCommand(workflowCmd)
}

var workflowCmd = &cobra.Command{
	Use:   "workflow",
	Short: "View and manage the process workflow",
	Long: `View and manage the process workflow YAML that defines task states,
transitions, gates, and hints.

The active workflow is loaded from .weft/process.yaml when present, then from
.weft/workflows/default.yaml, falling back to the bundled default. Use
'weft workflow show' to validate and view the active workflow and 'weft
workflow reset' to restore the bundled default workflow file.
'weft tasks dispatch' resolves the active workflow through the same file-tier loader.`,
}

var workflowShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Print the active workflow YAML to stdout",
	Long: `Validate and print the active workflow YAML to stdout. Local execution
choices from .weft/execution.local.yaml are reported separately on stderr. Resolution matches
runtime file precedence: .weft/process.yaml, then
.weft/workflows/default.yaml, then the bundled default. Invalid YAML is
reported instead of printing an unrelated fallback workflow.
'weft tasks dispatch' resolves the active workflow through the same file-tier loader.

` + workflowProjectGuidance,
	RunE: runWorkflowShow,
}

var workflowResetCmd = &cobra.Command{
	Use:   "reset",
	Short: "Reset the workflow to the embedded default",
	Long: `Overwrite .weft/workflows/default.yaml with the embedded default workflow.
This discards any customizations. Use --force to skip the confirmation prompt.`,
	RunE: runWorkflowReset,
}

func runWorkflowShow(cmd *cobra.Command, args []string) error {
	project, _ := cmd.Flags().GetBool("project")
	root := findProjectRoot()
	disabled, err := plugin.ResolveDisabledSet(root, nil)
	if err != nil {
		return err
	}
	file, err := process.LoadProjectWorkflowFile(root)
	if err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			return fmt.Errorf("reading workflow file: %w", pathErr)
		}
		return err
	}
	if file != nil {
		if err := validateWorkflowDefinitionInventory(cmd, root, file.Definition, file.Path, file.Data); err != nil {
			return err
		}
		if err := reportLocalExecution(cmd, root, file); err != nil {
			return err
		}
		return writeWorkflowShow(cmd, file.Data, file.Definition.Gates, project && file.Tier != 1)
	}

	defaultWorkflow, workflowErr := defaultWorkflowYAML(root, disabled)
	if workflowErr != nil {
		if errors.Is(workflowErr, errDefaultWorkflowDisabled) {
			return fmt.Errorf("default workflow unavailable: weft-local is in plugins_disabled. Install a workflow plugin or remove weft-local from the disable list")
		}
		return fmt.Errorf("loading default workflow: %w", workflowErr)
	}
	const source = "bundled default workflow"
	def, err := process.ParseAndValidate(defaultWorkflow, source)
	if err != nil {
		return err
	}
	if err := validateWorkflowDefinitionInventory(cmd, root, def, source, defaultWorkflow); err != nil {
		return err
	}
	return writeWorkflowShow(cmd, defaultWorkflow, def.Gates, project)
}

func writeWorkflowShow(cmd *cobra.Command, data []byte, gates map[string]process.GateConfig, project bool) error {
	if project && len(gates) != 0 {
		var document yaml.Node
		if err := yaml.Unmarshal(data, &document); err != nil {
			return fmt.Errorf("read project template source: %w", err)
		}

		declarations := make(map[string]struct{}, len(gates))
		for name := range gates {
			declarations[name] = struct{}{}
		}
		var gateMapping yaml.Node
		if err := gateMapping.Encode(declarations); err != nil {
			return fmt.Errorf("encode project gate declarations: %w", err)
		}
		setProjectGateMapping(document.Content[0], &gateMapping)

		var rendered bytes.Buffer
		encoder := yaml.NewEncoder(&rendered)
		encoder.SetIndent(2)
		if err := encoder.Encode(&document); err != nil {
			return fmt.Errorf("encode project workflow: %w", err)
		}
		if err := encoder.Close(); err != nil {
			return fmt.Errorf("finish encoding project workflow: %w", err)
		}
		data = rendered.Bytes()
	}
	_, err := cmd.OutOrStdout().Write(data)
	return err
}

func setProjectGateMapping(workflow, gates *yaml.Node) {
	for i := 0; i < len(workflow.Content); i += 2 {
		key := workflow.Content[i]
		if key.Kind == yaml.AliasNode {
			key = key.Alias
		}
		if key.Value == "gates" {
			workflow.Content[i+1] = gates
			restoreWorkflowAnchors(workflow, make(map[*yaml.Node]bool))
			return
		}
	}
	// An explicit key overrides gate bodies inherited through a YAML merge.
	workflow.Content = append(workflow.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "gates"}, gates)
}

// If a removed gate body defined an anchor used elsewhere, move its definition
// to the first surviving alias so other workflow fields keep their values.
func restoreWorkflowAnchors(node *yaml.Node, emitted map[*yaml.Node]bool) {
	if node.Kind == yaml.AliasNode && !emitted[node.Alias] {
		emitted[node.Alias] = true
		*node = *node.Alias
	}
	if node.Anchor != "" {
		emitted[node] = true
	}
	for _, child := range node.Content {
		restoreWorkflowAnchors(child, emitted)
	}
}

func runWorkflowReset(cmd *cobra.Command, args []string) error {
	force, _ := cmd.Flags().GetBool("force")

	root := findProjectRoot()
	disabled, err := plugin.ResolveDisabledSet(root, nil)
	if err != nil {
		return err
	}
	workflowsDir := filepath.Join(root, ".weft", "workflows")
	workflowPath := filepath.Join(workflowsDir, "default.yaml")
	defaultWorkflow, err := defaultWorkflowYAML(root, disabled)
	if err != nil {
		if errors.Is(err, errDefaultWorkflowDisabled) {
			return fmt.Errorf("default workflow unavailable: weft-local is in plugins_disabled. Install a workflow plugin or remove weft-local from the disable list")
		}
		return fmt.Errorf("loading default workflow: %w", err)
	}

	// Check if the file exists and differs from the bundled workflow.
	if !force {
		existing, err := os.ReadFile(workflowPath)
		if err == nil && !pristineDefaultWorkflow(existing, defaultWorkflow) {
			fmt.Fprint(cmd.OutOrStdout(), "This will overwrite your customized workflow. Use --force to confirm.\n")
			return nil
		}
		// If file doesn't exist or matches embedded, proceed without confirmation.
	}

	// Ensure the workflows directory exists.
	if err := os.MkdirAll(workflowsDir, 0755); err != nil {
		return fmt.Errorf("creating workflows directory: %w", err)
	}

	if err := os.WriteFile(workflowPath, defaultWorkflowFile(defaultWorkflow), 0644); err != nil {
		return fmt.Errorf("writing workflow file: %w", err)
	}

	fmt.Fprintln(cmd.OutOrStdout(), "Workflow reset to embedded default")
	return nil
}

// validateWorkflowDefinitionInventory performs authoring validation using only static
// declarations. It deliberately does not boot or probe a plugin process.
func validateWorkflowDefinitionInventory(cmd *cobra.Command, root string, def *process.ProcessDefinition, source string, data []byte) error {
	disabled, err := plugin.ResolveDisabledSet(root, nil)
	if err != nil {
		return fmt.Errorf("resolve gate inventory configuration: %w", err)
	}
	discovered, err := plugin.DiscoverAllIncludingDisabled(root, true)
	if err != nil {
		return fmt.Errorf("discover gate inventory: %w", err)
	}
	warnings, err := process.ValidateGateInventory(def, plugin.StaticGateInventory(discovered, disabled))
	for _, warning := range warnings {
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), warning)
	}
	if err != nil {
		return fmt.Errorf("load process %q: %w", source, err)
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	checked, err := plugin.InspectTaskWorkflow(ctx, root, discovered, disabled, def.Name, string(data))
	if err != nil {
		return fmt.Errorf("load process %q: %w", source, err)
	}
	if !checked {
		fmt.Fprintln(cmd.ErrOrStderr(), "Stored-task compatibility unverified: no storage validator declared.")
	}
	return nil
}

// reportLocalExecution keeps the YAML stream usable for redirection.
func reportLocalExecution(cmd *cobra.Command, root string, file *process.ProjectWorkflowFile) error {
	if len(file.StageOverrides) == 0 {
		return nil
	}
	var summary strings.Builder
	rel, err := filepath.Rel(root, file.Path)
	if err != nil {
		return err
	}
	fmt.Fprintf(&summary, "workflow=%q tier=%d\n", filepath.ToSlash(rel), file.Tier)
	for _, name := range slices.Sorted(maps.Keys(file.StageOverrides)) {
		v := file.StageOverrides[name]
		write := func(field, value string) {
			fmt.Fprintf(&summary, "state=%q execution.%s=%q source=%q\n", name, field, value, process.LocalExecutionPath)
		}
		if v.Engine != nil {
			write("engine", *v.Engine)
		}
		if v.Model != nil {
			write("model", *v.Model)
		}
		for _, k := range slices.Sorted(maps.Keys(v.Options)) {
			write(fmt.Sprintf("options[%q]", k), v.Options[k])
		}
	}
	_, err = fmt.Fprint(cmd.ErrOrStderr(), summary.String())
	return err
}
