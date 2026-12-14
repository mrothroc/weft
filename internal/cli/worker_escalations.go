package cli

import (
	"context"
	"encoding/json"
	"io"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/daemon/escalation"
)

var workerEscalationsCmd = newWorkerEscalationsCommand(readWorkerEscalations)

func newWorkerEscalationsCommand(read func(context.Context) (escalation.PendingReport, error)) *cobra.Command {
	return &cobra.Command{
		Use:         "escalations",
		Short:       "List the current project's pending worker decisions as JSON (deprecated, use weft decisions list)",
		Args:        cobra.NoArgs,
		Annotations: map[string]string{requiresAppAnnotation: "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			report, err := read(cmd.Context())
			if err != nil {
				return err
			}
			if err := json.NewEncoder(cmd.OutOrStdout()).Encode(report); err != nil {
				return err
			}
			_, _ = io.WriteString(cmd.ErrOrStderr(), "Deprecated. Use weft decisions list --view requests --subject-kind run --all-projects\n")
			return nil
		},
	}
}

func readWorkerEscalations(ctx context.Context) (escalation.PendingReport, error) {
	var reader *escalation.PendingReader
	if cliApp != nil {
		reader = cliApp.PendingEscalationReader()
	}
	return reader.Read(ctx)
}
