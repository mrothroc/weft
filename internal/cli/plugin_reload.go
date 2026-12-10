package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// pluginReloadCmd is registered onto the parent `plugin` command in
// plugin.go's init() — this file just defines the constructor so we don't
// rely on package-init ordering between plugin.go and plugin_reload.go.

// pluginReloadCmd surfaces the host-side `PluginManager.ReloadPlugin`
// primitive to operators iterating on plugin code.
//
// IMPORTANT: The weft CLI runs in a SEPARATE OS process from the running
// MCP host (the long-lived `weft mcp` child of Claude Code). A CLI subcommand
// therefore cannot reach into the running host's plugin manager to restart
// its in-host stdio children. What `weft plugin reload` CAN do:
//
//  1. Verify the named plugin is installed at the expected location.
//
//  2. Print the exact MCP tool invocation the operator should run from
//     inside Claude Code to actually reload the plugin in the live session:
//
//     mcp__weft__config action=reload_plugin name=<name>
//
// Once that MCP tool action runs, the host calls PluginManager.ReloadPlugin
// directly and fires notifications/tools/list_changed so the new tool
// catalog reaches the client without a Claude Code restart.
func pluginReloadCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "reload <name>",
		Short: "Reload a plugin's binary + manifest in the running MCP host (via MCP tool action)",
		Long: `Reload a plugin without restarting your MCP client's session.

The weft CLI runs in a separate process from the MCP host, so this
subcommand cannot directly respawn the host's plugin children. It
verifies the install location and prints the MCP tool action that
performs the in-host reload:

  mcp__weft__config action=reload_plugin name=<name>

Run that tool call from inside your MCP client and the host will tear
down the plugin's stdio child, re-read the manifest from disk, re-spawn
with the new binary, and re-register the tool catalog
(notifications/tools/list_changed) so the change is visible without a
session restart.

Embedded plugins cannot be reloaded — their code is compiled into the
host binary. Reload is only supported for disk-installed plugins.`,
		Args: cobra.ExactArgs(1),
		RunE: unboundInvocation,
	}
	cmd.Flags().Bool("project", false, "look in project-local .weft/plugins/ instead of ~/.weft/plugins/")
	return cmd
}

func runPluginReload(cmd *cobra.Command, args []string, inputs runtimepath.ProcessInputs) error {
	name := args[0]
	projectFlag, _ := cmd.Flags().GetBool("project")

	dir, err := resolvePluginInstallDir(name, projectFlag, inputs)
	if err != nil {
		return err
	}

	fmt.Printf("Plugin %q installed at %s\n", name, dir)
	fmt.Println()
	fmt.Println("To reload this plugin in the running MCP session without a host-process")
	fmt.Println("restart, invoke the following tool from inside your MCP client:")
	fmt.Println()
	fmt.Printf("  mcp__weft__config action=reload_plugin name=%s\n", name)
	fmt.Println()
	fmt.Println("Equivalent JSON-RPC tool call:")
	fmt.Printf(`  {"name":"config","arguments":{"action":"reload_plugin","name":%q}}`+"\n", name)
	fmt.Println()
	fmt.Println("Note: a known MCP-client gap is that /mcp reconnect does NOT refresh")
	fmt.Println("the deferred-tool registry. If a previously-unavailable tool needs to become")
	fmt.Println("available (rather than an already-available tool's behavior changing), a full")
	fmt.Println("MCP client restart is currently required. The host correctly emits")
	fmt.Println("notifications/tools/list_changed; the client just does not refresh deferred")
	fmt.Println("tool schemas on that signal. Tracked upstream.")
	return nil
}

// resolvePluginInstallDir resolves where the named plugin is installed,
// preferring an eligible project installation, then the user installation.
// Project-only lookups require a bound project.
func resolvePluginInstallDir(name string, projectOnly bool, inputs runtimepath.ProcessInputs) (string, error) {
	projectBase, projectErr := projectFor(inputs).pluginInstallBase()
	var projectDir string
	if projectErr == nil {
		projectDir = filepath.Join(projectBase, name)
		if info, err := os.Stat(projectDir); err == nil && info.IsDir() {
			return projectDir, nil
		}
	}
	if projectOnly {
		if projectErr != nil {
			return "", projectErr
		}
		return "", fmt.Errorf("plugin %q not found at project location %s", name, projectDir)
	}

	home, err := inputs.Paths.Home, inputs.Paths.HomeErr
	if err != nil {
		return "", fmt.Errorf("getting home directory: %w", err)
	}
	userDir := filepath.Join(plugin.UserPluginDirectory(home), name)
	if info, err := os.Stat(userDir); err == nil && info.IsDir() {
		return userDir, nil
	}

	checked := userDir
	if projectDir != "" {
		checked = projectDir + " and " + userDir
	}
	return "", WrapWithSuggestion(fmt.Errorf("plugin %q not found (checked %s)", name, checked), "weft plugin list")
}
