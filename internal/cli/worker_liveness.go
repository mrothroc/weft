package cli

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

// The factory lets CLI tests inject the app's bound reader without booting plugins.
var workerLivenessReaderFactory = defaultWorkerLivenessReader

func defaultWorkerLivenessReader() (*consumerliveness.Reader, error) {
	if cliApp == nil {
		return nil, fmt.Errorf("worker liveness unavailable: application is not initialized")
	}
	reader := cliApp.WorkerLivenessReader()
	if reader == nil {
		return nil, fmt.Errorf("worker liveness unavailable: no consumer reader configured")
	}
	return reader, nil
}

// workerLivenessCmd asks whether a worker is currently draining this project's
// task queue — the same live-consumer question redispatch gates on. It reports
// the project's drain pulse (per worker id), NOT a process check: `weft worker
// list` answers the identity-verified PID-roster question, so a `live` state
// here with no `alive` roster row is exactly the crashed worker that still
// counts as a consumer.
var workerLivenessCmd = newWorkerLivenessCommand()

func newWorkerLivenessCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "liveness",
		Short: "Show whether a worker is draining this project's task queue",
		Long: "Run weft worker liveness to read the dispatch-consumer pulse for the current project — the same " +
			"check redispatch performs before admitting work. It prints state=live|stale|absent|unavailable as JSON. " +
			"This reads the project's drain pulse (per worker id), not process PIDs; `weft worker list` answers that " +
			"different question. `unavailable` means the question could not be evaluated (no provider, or the provider " +
			"errored) and exits non-zero.",
		Args: cobra.NoArgs,
		// `worker` skips App boot for its other verbs; this one reads through the
		// app's bound consumer reader, so it opts back in.
		Annotations: map[string]string{requiresAppAnnotation: "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			reader, err := workerLivenessReaderFactory()
			if err != nil {
				return err
			}
			return runWorkerLiveness(cmd.Context(), cmd, reader)
		},
	}
}

// runWorkerLiveness renders the shared report as JSON on stdout in ALL four
// states — it is a read reporting a verdict, and suppressing the document would
// defeat the purpose. Only `unavailable` is a non-zero exit: it is the one state
// that is not an answer (the provider could not be consulted), and a read that
// talks to a provider must not report success when none answered.
func runWorkerLiveness(ctx context.Context, cmd *cobra.Command, reader *consumerliveness.Reader) error {
	report, err := reader.Read(ctx)
	if err != nil {
		return err
	}

	encoded, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("encoding worker liveness: %w", err)
	}
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(encoded)); err != nil {
		return err
	}

	if report.State == consumerliveness.StateUnavailable {
		return workerLivenessUnavailableError{detail: report.Detail}
	}
	return nil
}

// workerLivenessUnavailableError carries the PLUGIN_UNAVAILABLE exit code (5),
// mirroring gateExitCodes (internal/cli/gate.go): a provider that could not be
// consulted is an operational failure, not a successful read.
type workerLivenessUnavailableError struct{ detail string }

func (e workerLivenessUnavailableError) Error() string {
	if e.detail == "" {
		return "worker liveness unavailable"
	}
	return "worker liveness unavailable: " + e.detail
}

// ExitCode reports the host's PLUGIN_UNAVAILABLE code so commandExitCode
// propagates it instead of the generic 1.
func (e workerLivenessUnavailableError) ExitCode() int { return 5 }
