package cli

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp/docs"
	"wefthq.dev/weft/internal/plugin"
)

// ensurePluginDocsRegistered scans discoverable plugin manifests and registers
// their bundle.docs topics into the global docs registry, so the CLI docs
// commands resolve plugin-provided topics (release-planning, etc.) without
// booting the app/plugin runtime — mirroring how MCP populates the registry at
// app boot. Best effort: a discovery error is logged and swallowed so core
// topics still serve.
func ensurePluginDocsRegistered() {
	if err := app.RegisterDiscoveredPluginDocs(projectRoot()); err != nil {
		slog.Warn("failed to register plugin bundle docs for CLI docs commands", "error", err)
	}
}

// dedupeTopicsByName collapses topics that share a name, keeping the first
// occurrence. TopicsExcluding already deduplicates ranked candidates; this
// defensive helper also supports callers passing an unnormalized list.
// Two plugins can legitimately declare the same topic (e.g. the
// installed cloud plugin and the bundled weft-local plugin both surface the
// sdlc-contract planning topics), so the flat registry list can contain
// duplicate names before resolution. Preserve the resolver's ranked order.
func dedupeTopicsByName(topics []docs.Topic) []docs.Topic {
	seen := make(map[string]struct{}, len(topics))
	out := topics[:0]
	for _, t := range topics {
		if _, dup := seen[t.Name]; dup {
			continue
		}
		seen[t.Name] = struct{}{}
		out = append(out, t)
	}
	return out
}

func init() {
	rootCmd.AddCommand(docsCmd)

	docsGetCmd.Flags().String("topic", "", "documentation topic name (or pass positionally)")
	docsGetCmd.Flags().Bool("provenance", false, "show provenance only in text; content and provenance in JSON")
	RegisterOutputFlag(docsGetCmd)
	registerReadJSONFlag(docsGetCmd)

	RegisterOutputFlag(docsListCmd)
	registerReadJSONFlag(docsListCmd)

	docsCmd.AddCommand(docsListCmd)
	docsCmd.AddCommand(docsGetCmd)
}

var docsCmd = &cobra.Command{
	Use:   "docs",
	Short: "Access process documentation and guides",
	Long: `Access embedded process documentation and guides.

Subcommands:
  list    List available documentation topics
  get     Get documentation for a specific topic`,
}

var docsListCmd = &cobra.Command{
	Use:   "list",
	Short: "List available documentation topics",
	RunE: func(cmd *cobra.Command, args []string) error {
		ensurePluginDocsRegistered()
		disabled, err := plugin.ResolveDisabledSet(projectRoot(), nil)
		if err != nil {
			return err
		}
		overrideDir := filepath.Join(projectRoot(), ".weft", "docs")
		topics := dedupeTopicsByName(docs.TopicsExcluding(disabled))
		f := NewFormatter(cmd)
		defer f.Done()

		if !f.IsText() {
			type topicRow struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Owner       string `json:"owner"`
				Source      string `json:"source"`
			}
			rows := make([]topicRow, len(topics))
			for i, t := range topics {
				r, ok := docs.Resolve(t.Name, overrideDir, disabled)
				if !ok {
					slog.Warn("documentation inventory source unavailable", "topic", t.Name, "error", "selected documentation source could not be resolved")
					r.Provenance.Owner = "unavailable"
					r.Provenance.Source = "unavailable"
				}
				rows[i] = topicRow{Name: t.Name, Description: t.Description, Owner: r.Provenance.Owner, Source: r.Provenance.Source}
			}
			return f.PrintList(rows)
		}

		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(w, "NAME\tOWNER\tSOURCE\tDESCRIPTION")
		for _, t := range topics {
			r, ok := docs.Resolve(t.Name, overrideDir, disabled)
			if !ok {
				slog.Warn("documentation inventory source unavailable", "topic", t.Name, "error", "selected documentation source could not be resolved")
				r.Provenance.Owner = "unavailable"
				r.Provenance.Source = "unavailable"
			}
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", t.Name, r.Provenance.Owner, r.Provenance.Source, t.Description)
		}
		return w.Flush()
	},
}

var docsGetCmd = &cobra.Command{
	Use:   "get [topic]",
	Args:  cobra.MaximumNArgs(1),
	Short: "Get documentation for a specific topic",
	Long: `Get the full documentation for a specific topic.

Examples:
  weft docs get release-planning
  weft docs get --topic release-planning`,
	RunE: func(cmd *cobra.Command, args []string) error {
		ensurePluginDocsRegistered()
		topic, _ := cmd.Flags().GetString("topic")
		if len(args) == 1 {
			if topic != "" && topic != args[0] {
				return fmt.Errorf("positional topic and --topic disagree")
			}
			topic = args[0]
		}
		if topic == "" {
			return fmt.Errorf("topic is required: use weft docs get <topic> or --topic <topic>")
		}
		overrideDir := filepath.Join(projectRoot(), ".weft", "docs")

		disabled, err := plugin.ResolveDisabledSet(projectRoot(), nil)
		if err != nil {
			return err
		}
		provenance, _ := cmd.Flags().GetBool("provenance")
		if provenance {
			r, ok := docs.Resolve(topic, overrideDir, disabled)
			if !ok {
				return NotFoundErr("topic", topic, "weft docs list")
			}
			r.Provenance.BundledComparison, r.Provenance.BundledReference, r.Provenance.ComparisonReason = app.CompareBundledDoc(topic, r.Content)
			body, err := docs.Render(topic, r.Content, docs.CLI)
			if err != nil {
				return err
			}
			r.Content = body
			r.Provenance.RenderedSHA256 = docs.Digest(body)
			f := NewFormatter(cmd)
			defer f.Done()
			if !f.IsText() {
				return f.PrintItem(r)
			}
			// The text diagnostic never includes or prefixes the served body.
			encoder := json.NewEncoder(cmd.OutOrStdout())
			encoder.SetIndent("", "  ")
			return encoder.Encode(r.Provenance)
		}

		content, ok, err := docs.GetForSurface(topic, overrideDir, disabled, docs.CLI)
		if err != nil {
			return err
		}
		if !ok {
			return NotFoundErr("topic", topic, "weft docs list")
		}

		f := NewFormatter(cmd)
		defer f.Done()

		if !f.IsText() {
			return f.PrintItem(struct {
				Topic   string `json:"topic"`
				Content string `json:"content"`
			}{Topic: topic, Content: content})
		}

		_, err = fmt.Fprint(cmd.OutOrStdout(), content)
		return err
	},
}
