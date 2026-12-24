package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/daemon/escalation"
)

var workerEscalationsCmd = newWorkerEscalationsCommand(readWorkerEscalations)

func newWorkerEscalationsCommand(read func(context.Context) (escalation.PendingReport, error)) *cobra.Command {
	cmd := &cobra.Command{
		Use:         "escalations",
		Short:       "List the current project's pending worker decisions as JSON (deprecated, use weft decisions list)",
		Args:        cobra.NoArgs,
		Annotations: map[string]string{requiresAppAnnotation: "true"},
	}
	outputFormat := cmd.Flags().String("output-format", "json", "Output format: json or table")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		format := *outputFormat
		if format != "json" && format != "table" {
			return fmt.Errorf("--output-format must be json or table, got %q", format)
		}
		report, err := read(cmd.Context())
		if err != nil {
			return err
		}
		if format == "table" {
			if err := renderWorkerEscalationsTable(cmd.OutOrStdout(), report); err != nil {
				return err
			}
		} else if err := json.NewEncoder(cmd.OutOrStdout()).Encode(report); err != nil {
			return err
		}
		_, _ = io.WriteString(cmd.ErrOrStderr(), "Deprecated. Use weft decisions list --view requests --subject-kind run --all-projects\n")
		return nil
	}
	return cmd
}

// renderWorkerEscalationsTable prints one row per parked decision. Every empty
// cell is "-", so a legacy row with no park evidence stays visible rather than
// collapsing the columns. Cells are sanitized to keep a crafted question from
// injecting tabs or control bytes into the layout.
func renderWorkerEscalationsTable(out io.Writer, report escalation.PendingReport) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "TASK\tQUESTION\tOPTIONS\tAGE\tPLACEMENT\tRUN\tPARKED HEAD"); err != nil {
		return err
	}
	for _, row := range report.Escalations {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			sanitizeCell(dashIfEmpty(row.TaskID)),
			sanitizeCell(dashIfEmpty(row.Question)),
			sanitizeCell(dashIfEmpty(strings.Join(row.Options, ", "))),
			escalationAge(row.AgeSeconds),
			sanitizeCell(dashIfEmpty(row.Placement)),
			sanitizeCell(dashIfEmpty(row.RunID)),
			sanitizeCell(dashIfEmpty(row.ParkedHead)),
		); err != nil {
			return err
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if len(report.EnvironmentProblems) == 0 {
		return nil
	}
	if _, err := fmt.Fprintln(out, "\nENVIRONMENT PROBLEMS"); err != nil {
		return err
	}
	ew := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(ew, "RUN\tTASK\tKIND\tDETAIL\tOCCURRED"); err != nil {
		return err
	}
	for _, row := range report.EnvironmentProblems {
		if _, err := fmt.Fprintf(ew, "%s\t%s\t%s\t%s\t%s\n",
			sanitizeCell(dashIfEmpty(row.RunID)),
			sanitizeCell(dashIfEmpty(row.TaskID)),
			sanitizeCell(row.Kind),
			sanitizeCell(row.Detail),
			sanitizeCell(dashIfEmpty(row.OccurredAt)),
		); err != nil {
			return err
		}
	}
	return ew.Flush()
}

func dashIfEmpty(value string) string {
	if strings.TrimSpace(value) == "" {
		return "-"
	}
	return value
}

// escalationAge renders an age in seconds as the largest one or two units, for
// example "2h5m", "30m" or "45s". A non-positive age has no rendered value.
func escalationAge(seconds int64) string {
	if seconds <= 0 {
		return "-"
	}
	d := time.Duration(seconds) * time.Second
	hours := int(d.Hours())
	minutes := int(d.Minutes()) % 60
	if hours > 0 {
		if minutes == 0 {
			return fmt.Sprintf("%dh", hours)
		}
		return fmt.Sprintf("%dh%dm", hours, minutes)
	}
	if minutes > 0 {
		return fmt.Sprintf("%dm", minutes)
	}
	return fmt.Sprintf("%ds", int(d.Seconds())%60)
}

func readWorkerEscalations(ctx context.Context) (escalation.PendingReport, error) {
	var reader *escalation.PendingReader
	if cliApp != nil {
		reader = cliApp.PendingEscalationReader()
	}
	return reader.Read(ctx)
}
