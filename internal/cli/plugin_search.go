package cli

import (
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/plugin"
)

func pluginSearchCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "search [query]",
		Short: "Search the plugin registry",
		Long: `Search the remote plugin registry for plugins matching a query.

The query is matched case-insensitively against plugin names and descriptions.
If no query is provided, all available plugins are listed.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			registryURL, _ := cmd.Flags().GetString("registry")

			rc := plugin.NewRegistryClient(registryURL)
			index, err := rc.FetchIndex()
			if err != nil {
				return fmt.Errorf("fetching registry: %w", err)
			}

			var query string
			if len(args) > 0 {
				query = strings.ToLower(args[0])
			}

			matches := filterRegistryEntries(index.Plugins, query)
			jsonMode := GetOutputMode(cmd) == OutputJSON
			if len(matches) == 0 {
				if query != "" {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "No plugins matching %q found in registry\n", query)
				} else {
					_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "No plugins available in registry")
				}
				if jsonMode {
					return writeJSON(cmd.OutOrStdout(), []plugin.RegistryEntry{})
				}
				return nil
			}
			if jsonMode {
				return writeJSON(cmd.OutOrStdout(), matches)
			}

			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tVERSION\tDESCRIPTION")
			for _, entry := range matches {
				desc := entry.Description
				if len(desc) > 60 {
					desc = desc[:57] + "..."
				}
				fmt.Fprintf(w, "%s\t%s\t%s\n", entry.Name, entry.Version, desc)
			}
			return w.Flush()
		},
	}
	cmd.Flags().String("registry", "", "custom registry URL (default: "+plugin.DefaultRegistryURL+")")
	registerReadJSONFlag(cmd)
	return cmd
}

// filterRegistryEntries returns entries whose name or description contain the
// query substring (case-insensitive). If query is empty, all entries are returned.
func filterRegistryEntries(entries []plugin.RegistryEntry, query string) []plugin.RegistryEntry {
	if query == "" {
		return entries
	}
	queryLower := strings.ToLower(query)
	var matches []plugin.RegistryEntry
	for _, entry := range entries {
		nameLower := strings.ToLower(entry.Name)
		descLower := strings.ToLower(entry.Description)
		if strings.Contains(nameLower, queryLower) || strings.Contains(descLower, queryLower) {
			matches = append(matches, entry)
		}
	}
	return matches
}
