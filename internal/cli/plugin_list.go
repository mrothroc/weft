package cli

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/plugin"
)

// pluginListDiscoverAllIncludingDisabled uses the same source precedence and
// deduplication as runtime discovery, explicitly retaining disabled rows for
// status reporting. Overridable in tests.
var pluginListDiscoverAllIncludingDisabled = plugin.DiscoverAllIncludingDisabled

// pluginInfo is the JSON-serializable representation of an installed plugin.
// ConsumesCredentials surfaces the manifest's least-privilege declaration:
// when true, the loader passes operator credential env vars (WEFT_API_TOKEN
// et al.) to this plugin's process; when false (the default), those keys
// are explicitly stripped from the plugin's inherited environment.
//
// Status (enabled|disabled) is sourced from cfg.PluginsDisabled rather than
// the live PluginManager so the field is correct even when no App is
// constructed. Counts surfaces declared bundle contribution counts and shows
// what is being SUPPRESSED when a plugin is disabled, which is the primary
// diagnostic question users have when wiring `plugins_disabled`.
type pluginInfo struct {
	Name                string             `json:"name"`
	Version             string             `json:"version"`
	Source              string             `json:"source"`
	Directory           string             `json:"directory"`
	Transport           string             `json:"transport"`
	Components          []string           `json:"components"`
	ConsumesCredentials bool               `json:"consumes_credentials"`
	Status              string             `json:"status"`
	Counts              pluginContribCount `json:"contribution_counts"`
}

// pluginContribCount summarises a plugin's declared bundle contributions plus
// the gates the manifest declares (which are not part of bundle, but are still
// contributed to the host).
type pluginContribCount struct {
	Tools         int `json:"tools"`
	Workflows     int `json:"workflows"`
	Docs          int `json:"docs"`
	Skills        int `json:"skills"`
	SlashCommands int `json:"slash_commands"`
	Gates         int `json:"gates"`
}

// pluginStatus returns "disabled" if the plugin's name is in the project's
// plugins_disabled list, otherwise "enabled".
func pluginStatus(name string, disabled map[string]struct{}) string {
	if _, ok := disabled[name]; ok {
		return "disabled"
	}
	return "enabled"
}

// pluginContributionCounts summarises the declared bundle contributions plus
// gate types from a manifest. Returns zero values if the plugin has no bundle.
func pluginContributionCounts(m *plugin.Manifest) pluginContribCount {
	if m == nil {
		return pluginContribCount{}
	}
	counts := pluginContribCount{Gates: len(m.GateTypes())}
	if m.Bundle == nil {
		return counts
	}
	counts.Tools = len(m.Bundle.Tools)
	counts.Workflows = len(m.Bundle.Workflows)
	counts.Docs = len(m.Bundle.Docs)
	counts.Skills = len(m.Bundle.Skills)
	counts.SlashCommands = len(m.Bundle.SlashCommands)
	return counts
}

func pluginListV2Cmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List installed plugins",
		Long: `List all installed plugins, including the embedded weft-local plugin.

Scans project-local (.weft/plugins/) and user-global (~/.weft/plugins/)
directories for plugin manifests (plugin.json and plugin.yaml).

With --verbose (-v inherited from root), the table includes a CREDS column
indicating which plugins receive operator auth credentials (WEFT_API_TOKEN
et al.) at process spawn. Plugins without consumes_credentials in their
manifest have those env vars stripped from the inherited environment.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			outputFmt, _ := cmd.Flags().GetString("output")
			if cmd.Flags().Changed(plugin.ListOutputFormatFlag) {
				outputFmt, _ = cmd.Flags().GetString(plugin.ListOutputFormatFlag)
				switch outputFmt {
				case "table", "json":
				default:
					return fmt.Errorf("invalid --output-format %q: expected table or json", outputFmt)
				}
			}
			// Read root's persistent --verbose flag rather than defining a
			// conflicting local one. JSON output always includes the field.
			verbose, _ := cmd.Flags().GetBool("verbose")

			root := findProjectRoot()
			// Source rows from the loader's discovery path so the reported
			// SOURCE tier matches the tier the component router resolves.
			all, err := pluginListDiscoverAllIncludingDisabled(root)
			if err != nil {
				return fmt.Errorf("discovering plugins: %w", err)
			}

			// Build the disabled-set from config so verbose output can show
			// enabled/disabled status alongside contribution counts.
			disabled, err := plugin.ResolveDisabledSet(root, nil)
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			if outputFmt == "json" {
				return printPluginListJSON(out, all, disabled)
			}
			if len(all) == 0 {
				_, err := fmt.Fprintln(out, "No plugins installed")
				return err
			}
			return printPluginListTable(out, all, verbose, disabled)
		},
	}
	cmd.Flags().StringP("output", "o", "text", `output format: "text" or "json"`)
	cmd.Flags().String(plugin.ListOutputFormatFlag, "table", `output format: "table" or "json"`)
	return cmd
}

func printPluginListJSON(out io.Writer, plugins []plugin.DiscoveredPlugin, disabled map[string]struct{}) error {
	infos := make([]pluginInfo, len(plugins))
	for i, dp := range plugins {
		infos[i] = pluginInfo{
			Name:                dp.Manifest.Name,
			Version:             dp.Manifest.Version,
			Source:              dp.Source,
			Directory:           dp.Dir,
			Transport:           dp.Manifest.Transport,
			Components:          dp.Manifest.EnabledComponents(),
			ConsumesCredentials: dp.Manifest.ConsumesCredentials,
			Status:              pluginStatus(dp.Manifest.Name, disabled),
			Counts:              pluginContributionCounts(dp.Manifest),
		}
	}
	return writeJSON(out, infos)
}

// formatCounts renders the verbose-mode contribution counts column. Format:
// "T:<n> W:<n> D:<n> S:<n> C:<n> G:<n>" — single column to keep the
// table readable. T=tools, W=workflows, D=docs, S=skills, C=slash
// commands, G=gates.
func formatCounts(c pluginContribCount) string {
	return fmt.Sprintf("T:%d W:%d D:%d S:%d C:%d G:%d", c.Tools, c.Workflows, c.Docs, c.Skills, c.SlashCommands, c.Gates)
}

func printPluginListTable(out io.Writer, plugins []plugin.DiscoveredPlugin, verbose bool, disabled map[string]struct{}) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if verbose {
		if _, err := fmt.Fprintln(w, "NAME\tVERSION\tSOURCE\tSTATUS\tTRANSPORT\tCREDS\tCOUNTS\tCOMPONENTS\tDIRECTORY"); err != nil {
			return fmt.Errorf("writing header: %w", err)
		}
	} else {
		if _, err := fmt.Fprintln(w, "NAME\tVERSION\tSOURCE\tTRANSPORT\tCOMPONENTS\tDIRECTORY"); err != nil {
			return fmt.Errorf("writing header: %w", err)
		}
	}
	for _, dp := range plugins {
		m := dp.Manifest
		comps := strings.Join(m.EnabledComponents(), ", ")
		dir := dp.Dir
		if dir == "" {
			dir = "-"
		}
		if verbose {
			creds := "no"
			if m.ConsumesCredentials {
				creds = "yes"
			}
			counts := formatCounts(pluginContributionCounts(m))
			if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				m.Name, m.Version, dp.Source, pluginStatus(m.Name, disabled), m.Transport, creds, counts, comps, dir); err != nil {
				return fmt.Errorf("writing row: %w", err)
			}
		} else {
			if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
				m.Name, m.Version, dp.Source, m.Transport, comps, dir); err != nil {
				return fmt.Errorf("writing row: %w", err)
			}
		}
	}
	return w.Flush()
}
