package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"wefthq.dev/weft/internal/plugin"
)

func pluginRemoveCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "remove <name>",
		Aliases: []string{"uninstall"},
		Short:   "Remove an installed plugin",
		Long: `Remove an installed plugin by deleting its directory.

Also invokable as ` + "`weft plugin uninstall`" + ` — the two spellings are the
same command, so both prune managed client assets and print any pre_uninstall
notice.

Checks project-local (.weft/plugins/) and user-global (~/.weft/plugins/)
directories. Built-in/embedded plugins cannot be removed.

If the plugin declares a pre_uninstall notice, it is printed BEFORE the
directory is deleted (the manifest is gone afterward). After a successful
removal, managed client assets are refreshed for already-configured AI clients
so the removed plugin's skills/slash-commands are pruned (the mirror image of
the install-time sync). Pass --no-sync-assets to skip the prune.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			noSyncFlag, _ := cmd.Flags().GetBool("no-sync-assets")

			if err := removePlugin(name); err != nil {
				return err
			}
			// Prune the removed plugin's now-orphaned client assets. The same
			// aggregate-and-diff sync used at install time drops the removed
			// plugin from the desired set, so its managed files become removals.
			if noSyncFlag {
				return nil
			}
			runPostChangeAssetSync()
			return nil
		},
	}
	cmd.Flags().Bool("no-sync-assets", false, "skip pruning managed client assets (skills/slash-commands) for already-configured AI clients after removal")
	return cmd
}

// removePlugin deletes the plugin directory for the named plugin.
// It searches project-local first, then user-global. Returns an error
// if the plugin is not found or is an embedded plugin.
func removePlugin(name string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("getting home directory: %w", err)
	}
	var targetDir string
	if projectBase, err := boundProject().pluginInstallBase(); err == nil {
		projectDir := filepath.Join(projectBase, name)
		if info, err := os.Stat(projectDir); err == nil && info.IsDir() {
			targetDir = projectDir
		}
	}
	if targetDir == "" {
		userDir := filepath.Join(plugin.UserPluginDirectory(home), name)
		if info, err := os.Stat(userDir); err == nil && info.IsDir() {
			targetDir = userDir
		}
	}
	if targetDir == "" {
		return WrapWithSuggestion(
			fmt.Errorf("plugin %q is not installed", name),
			"weft plugin list",
		)
	}

	if pname, hooks := readInstalledPluginHooks(targetDir); hooks != nil {
		printLifecycleNotice("pre-uninstall", pname, hooks.PreUninstall)
	}
	if err := os.RemoveAll(targetDir); err != nil {
		return fmt.Errorf("removing plugin %q: %w", name, err)
	}

	_, _ = fmt.Fprintf(installOutput, "Removed plugin %q from %s\n", name, targetDir)
	return nil
}
