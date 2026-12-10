package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

func pluginUpdateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "update <name>",
		Short: "Update an installed plugin to the latest version",
		Long: `Check the remote registry for a newer version of the named plugin.
If a newer version is available, download and install it, replacing the
existing installation. If the plugin is already at the latest version,
a message is printed and no action is taken.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			registryURL, _ := cmd.Flags().GetString("registry")

			// Find the installed plugin.
			installedVersion, pluginsDir, err := findInstalledPlugin(name)
			if err != nil {
				return err
			}

			// Fetch registry index.
			rc := coreplugin.NewRegistryClient(registryURL)
			fmt.Fprintf(os.Stderr, "Checking for updates to %s...\n", name)

			index, err := rc.FetchIndex()
			if err != nil {
				return fmt.Errorf("fetching registry: %w", err)
			}

			entry := index.Lookup(name)
			if entry == nil {
				return WrapWithSuggestion(
					fmt.Errorf("plugin %q not found in registry", name),
					"weft plugin search",
				)
			}

			// Only update when the registry offers a strictly newer version.
			cmp, err := coreplugin.CompareSemver(entry.Version, installedVersion)
			if err != nil {
				return fmt.Errorf("comparing plugin versions: %w", err)
			}
			if cmp <= 0 {
				_, _ = fmt.Fprintf(installOutput, "Plugin %q is already at version %s (up to date)\n", name, installedVersion)
				return nil
			}

			_, _ = fmt.Fprintf(installOutput, "Updating %s: %s -> %s\n", name, installedVersion, entry.Version)

			if err := coreplugin.Install(entry, pluginsDir, nil); err != nil {
				return fmt.Errorf("updating plugin: %w", err)
			}

			_, _ = fmt.Fprintf(installOutput, "Updated plugin %q to version %s\n", name, entry.Version)

			// Print the plugin's declared post_update NOTICE, if any
			// (declarative, zero execution).
			if pname, hooks := readInstalledPluginHooks(filepath.Join(pluginsDir, name)); hooks != nil {
				printLifecycleNotice("post-update", pname, hooks.PostUpdate)
			}
			return nil
		},
	}
	cmd.Flags().String("registry", "", "custom registry URL (default: "+coreplugin.DefaultRegistryURL+")")
	return cmd
}

// findInstalledPlugin looks for an installed plugin by name in project-local
// and user-global plugin directories. Returns the installed version, the
// parent plugins directory, and any error.
func findInstalledPlugin(name string) (version string, pluginsDir string, err error) {
	if projectDir, err := boundProject().pluginInstallBase(); err == nil {
		if v, found := readInstalledVersion(filepath.Join(projectDir, name)); found {
			return v, projectDir, nil
		}
	}

	// Check user-global.
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", fmt.Errorf("getting home directory: %w", err)
	}
	userDir := plugin.UserPluginDirectory(home)
	if v, found := readInstalledVersion(filepath.Join(userDir, name)); found {
		return v, userDir, nil
	}

	return "", "", WrapWithSuggestion(
		fmt.Errorf("plugin %q is not installed", name),
		"weft plugin list",
	)
}

// readInstalledVersion reads the version from a plugin directory's manifest.
// It tries plugin.json first, then plugin.yaml. Returns the version and true
// if the plugin was found.
func readInstalledVersion(pluginDir string) (string, bool) {
	// Try plugin.json first.
	jsonPath := filepath.Join(pluginDir, "plugin.json")
	if data, err := os.ReadFile(jsonPath); err == nil {
		pm, err := plugin.ParsePackageManifest(data)
		if err == nil {
			return pm.Version, true
		}
	}

	// Try plugin.yaml.
	yamlPath := filepath.Join(pluginDir, "plugin.yaml")
	if data, err := os.ReadFile(yamlPath); err == nil {
		m, err := plugin.ParseManifest(data)
		if err == nil {
			return m.Version, true
		}
	}

	return "", false
}
