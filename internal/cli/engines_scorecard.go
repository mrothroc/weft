package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

var enginesScorecardInvokeSource = newEnginesScorecardInvoke

func init() {
	enginesCmd.AddCommand(enginesScorecardCmd)
	rootCmd.AddCommand(enginesCmd)
}

var enginesCmd = &cobra.Command{
	Use:   "engines",
	Short: "Inspect engine performance from local gate-evaluation history",
	Long:  "Inspect engine performance from local gate-evaluation history. Use 'weft engines scorecard' for per engine, model, effort and gate metrics.",
}

var enginesScorecardCmd = newEnginesScorecardCommand()

func newEnginesScorecardCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "scorecard",
		Short: "Show per engine, model, effort and gate omega metrics",
		Long: `Show per engine, model, effort and gate scores computed from local gate-evaluation history:
evaluations, first-attempt pass rate, omega and stability.

Rows are ordered by engine, model, effort and gate. Use --output-format json for
one JSON array with the same rows. An optional --since window accepts RFC3339,
a positive Go duration such as 24h, or whole days such as 7d (default 30d).`,
		Args: cobra.NoArgs,
		RunE: runEnginesScorecard,
	}
	cmd.Flags().String("project-id", "", "project ID whose local history to read (required)")
	cmd.Flags().String("output-format", "text", "output format: text or json")
	cmd.Flags().String("since", "", "window lower bound: RFC3339, positive duration (24h), or whole days (7d); default 30d")
	return cmd
}

func runEnginesScorecard(cmd *cobra.Command, _ []string) error {
	projectID, _ := cmd.Flags().GetString("project-id")
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return fmt.Errorf("--project-id is required")
	}
	format, _ := cmd.Flags().GetString("output-format")
	if format != "text" && format != "json" {
		return fmt.Errorf("--output-format must be text or json, got %q", format)
	}
	since, _ := cmd.Flags().GetString("since")
	if err := mcp.ValidateScorecardSince(since); err != nil {
		return fmt.Errorf("invalid --since: %w", err)
	}
	invoke, err := enginesScorecardInvokeSource()
	if err != nil {
		return err
	}
	rows, err := mcp.QueryEngineScorecard(cmd.Context(), invoke, projectID, since)
	if err != nil {
		return fmt.Errorf("engines scorecard: %w", err)
	}
	if format == "json" {
		enc := json.NewEncoder(cmd.OutOrStdout())
		return enc.Encode(rows)
	}
	return renderEnginesScorecardText(cmd.OutOrStdout(), projectID, rows)
}

func renderEnginesScorecardText(out io.Writer, projectID string, rows []mcp.EngineScorecardRow) error {
	if len(rows) == 0 {
		_, err := fmt.Fprintf(out, "No engine scorecard data for project %s.\n", projectID)
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "ENGINE\tMODEL\tEFFORT\tGATE\tEVALUATIONS\tFIRST_ATTEMPT_PASS_RATE\tOMEGA\tSTABLE"); err != nil {
		return err
	}
	for _, row := range rows {
		rate := "-"
		if row.FirstAttemptPassRate != nil {
			rate = strconv.FormatFloat(*row.FirstAttemptPassRate, 'g', -1, 64)
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\t%s\t%t\n",
			sanitizeCell(row.Engine),
			sanitizeCell(row.Model),
			sanitizeCell(row.Effort),
			sanitizeCell(row.Gate),
			row.Evaluations,
			rate,
			strconv.FormatFloat(row.Omega, 'g', -1, 64),
			row.Stable,
		); err != nil {
			return err
		}
	}
	return w.Flush()
}

func newEnginesScorecardInvoke() (mcp.DaemonInvoke, error) {
	if cliApp == nil {
		return nil, fmt.Errorf("engines scorecard unavailable: application is not initialized")
	}
	router, err := app.ResolveDaemonRouting(cliApp.DaemonComponentRouter())
	if err != nil {
		return nil, err
	}
	if router == nil || !router.HasDaemonProvider() {
		return nil, fmt.Errorf("engines scorecard unavailable: no daemon component is configured")
	}
	return func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		resp, err := router.RouteDaemon(ctx, &plugin.Request{
			Type:      plugin.TypeRequest,
			Component: "daemon",
			Method:    method,
			Params:    params,
			RequestID: uuid.NewString(),
		})
		if err != nil {
			return nil, err
		}
		return daemonproto.DecodeDaemonResponse(method, resp)
	}, nil
}
