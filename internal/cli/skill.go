package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/skill"
	"wefthq.dev/weft/internal/install"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/storepaths"
)

func init() {
	skillGenerateCmd.Flags().String("format", "claude", "output format: claude, gemini")
	skillGenerateCmd.Flags().StringP("output", "o", "", "write to file instead of stdout")

	RegisterOutputFlag(skillListCmd)
	registerReadJSONFlag(skillListCmd)

	skillCmd.AddCommand(skillGenerateCmd)
	skillCmd.AddCommand(skillListCmd)
	rootCmd.AddCommand(skillCmd)
}

var skillCmd = &cobra.Command{
	Use:   "skill",
	Short: "Manage skill composition",
	Long: `Compose skill documents from active plugins.

Skills are markdown files contributed by plugins that provide LLM instructions.
The 'generate' subcommand discovers active plugins, loads their skill.md
fragments, and composes them into a single skill document ordered by priority.
The 'list' subcommand lists the managed skills active plugins ship, with the
provenance values written into each weft-managed header.`,
}

type managedSkillRow struct {
	Plugin string `json:"plugin"`
	Stem   string `json:"stem"`
	Source string `json:"source"`
	Hash   string `json:"hash"`
}

var skillListCmd = &cobra.Command{
	Use:   "list",
	Short: "List managed skills shipped by active plugins",
	Long: `List every managed skill shipped by the active plugins.

Each row reports the plugin id, install stem, source (<plugin>/<id>) and the
short content hash that appears in the skill's weft-managed provenance header.
The hash is computed from the rendered managed skill content, so editing a
shipped skill changes its listed hash.

Use --output-format json (or --output json) for a JSON array of rows with the
keys plugin, stem, source and hash.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		merged, readSourceFile, err := aggregateInstallAssets(findProjectRoot())
		if err != nil {
			return err
		}
		rows := make([]managedSkillRow, 0, len(merged.Skills))
		for i := range merged.Skills {
			_, provenance, err := install.RenderManagedSkill(&merged.Skills[i], readSourceFile)
			if err != nil {
				return err
			}
			rows = append(rows, managedSkillRow{
				Plugin: provenance.Plugin,
				Stem:   provenance.Stem,
				Source: provenance.Source,
				Hash:   provenance.Hash,
			})
		}

		f := NewFormatter(cmd)
		defer f.Done()
		if !f.IsText() {
			return f.PrintList(rows)
		}

		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		if _, err := fmt.Fprintln(w, "PLUGIN\tSTEM\tSOURCE\tHASH"); err != nil {
			return err
		}
		for _, row := range rows {
			if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", row.Plugin, row.Stem, row.Source, row.Hash); err != nil {
				return err
			}
		}
		return w.Flush()
	},
}

var skillGenerateCmd = &cobra.Command{
	Use:         "generate",
	Annotations: map[string]string{requiresAppAnnotation: "true"},
	Short:       "Generate composite skill from active plugins",
	Long: `Generate a composite skill document by discovering active plugins and merging
their skill.md fragments. The base skill (core weft CLI instructions) is always
included. Plugin fragments are sorted by priority (ascending), then by source
(embedded < user < project), then by name.

Output is written to stdout by default; use --output to write to a file.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		format, _ := cmd.Flags().GetString("format")
		outputPath, _ := cmd.Flags().GetString("output")

		var checked *storepaths.CheckedDestination
		if outputPath != "" {
			var err error
			checked, err = storepaths.RefuseProtectedDestination(outputPath, nil, nil)
			if err != nil {
				return err
			}
			defer func() { _ = checked.Close() }()
		}
		composite, err := generateSkill(format)
		if err != nil {
			return err
		}

		if outputPath != "" {
			flags := os.O_RDWR
			if checked.Fresh() {
				flags |= os.O_CREATE | os.O_EXCL
			}
			file, err := checked.Root.OpenFile(checked.Name, flags, 0644)
			if err != nil {
				return err
			}
			if err = checked.VerifyFile(file); err == nil {
				err = file.Truncate(0)
			}
			if err == nil {
				_, err = file.Write([]byte(composite))
			}
			if err = errors.Join(err, file.Close()); err != nil {
				return fmt.Errorf("writing skill to %s: %w", outputPath, err)
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "Skill written to %s\n", outputPath)
			return nil
		}

		fmt.Print(composite)
		return nil
	},
}

// generateSkill discovers plugins, loads skill fragments, and composes them.
// The format parameter is accepted for future use (claude vs gemini output)
// but currently produces the same output for both.
func generateSkill(format string) (string, error) {
	// Validate format.
	switch format {
	case "claude", "gemini":
		// accepted
	default:
		return "", fmt.Errorf("unsupported format %q: must be claude or gemini", format)
	}

	root := findProjectRoot()

	discovered, ownership, err := discoverSkillPublication(root, false)
	if err != nil {
		return "", fmt.Errorf("discovering plugins: %w", err)
	}

	// Build PluginSkillInfo list by checking each plugin directory for skill.md.
	// If a plugin doesn't have skill.md on disk but declares the meta component,
	// try requesting it over the plugin's transport via meta/skill.
	var infos []skill.PluginSkillInfo
	for _, dp := range discovered {
		if !plugin.AdmitBundlePublication(dp.Manifest, ownership) {
			continue
		}
		// Try skill.md on disk first.
		if dp.Dir != "" {
			skillPath := filepath.Join(dp.Dir, "skill.md")
			if _, err := os.Stat(skillPath); err == nil {
				infos = append(infos, skill.PluginSkillInfo{
					PluginName: dp.Manifest.Name,
					Source:     dp.Source,
					SkillPath:  skillPath,
				})
				continue
			}
		}

		// Fall back to meta/skill over transport if the plugin supports it.
		if cliApp != nil {
			pm := cliApp.PluginManager()
			meta := pm.ComponentBindings("meta")[0]
			if mp, ok := pm.GetPlugin(dp.Manifest.Name); ok {
				_, owners := pm.PublicationSnapshot()
				if meta.Owner == dp.Manifest.Name && meta.Validate() == nil &&
					mp.Discovered.Dir == dp.Dir && mp.Discovered.Source == dp.Source &&
					plugin.AdmitBundlePublication(mp.Discovered.Manifest, owners) {
					content, err := plugin.QueryMetaSkill(context.Background(), mp.Transport, dp.Manifest.Name)
					if err != nil {
						continue
					}
					if content != "" {
						infos = append(infos, skill.PluginSkillInfo{
							PluginName: dp.Manifest.Name,
							Source:     dp.Source,
							Content:    content,
						})
					}
				}
			}
		}
	}

	// Set up the loader with the embedded base skill.
	loader := skill.NewSkillLoader()
	baseFragment, err := skill.ParseSkillFragment(skill.BaseSkillContent)
	if err != nil {
		return "", fmt.Errorf("parsing base skill: %w", err)
	}
	baseFragment.Source = "embedded"
	loader.SetBaseSkill(baseFragment)

	// Compose the final skill document.
	composite, err := loader.LoadAndCompose(infos)
	if err != nil {
		return "", fmt.Errorf("composing skill: %w", err)
	}

	return composite, nil
}
