package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/worker/logsink"
	"wefthq.dev/weft/internal/worker/logtail"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const defaultWorkerLogsLines = logtail.DefaultTailLines

// workerLogsCmd tails the log sink of a headless worker. The sink file is
// redacted at write time (see internal/worker/logsink), so this command only
// reads and prints the tail — no round-trip to the daemon is needed for a local
// file. C1's `worker start -d` writes the sink; this is the read side. The same
// resolve-then-tail logic backs the MCP `worker` tool's `logs` action via the
// shared internal/worker/logtail seam.
var workerLogsCmd = &cobra.Command{
	Use:   "logs WORKER_ID",
	Short: "Tail a headless worker's captured output",
	Long: "Run weft worker logs WORKER_ID to print the tail of a headless (-d) worker's captured " +
		"stdout/stderr from the selected WEFT_RUNTIME_DIR pool (default ~/.weft/runtime). Secrets are redacted at capture time. " +
		"Crash output is sanitized by the collector before persistence. A durable receipt reports unavailable or incomplete crash capture.",
	Args: cobra.ExactArgs(1),
	RunE: unboundInvocation,
}

func runWorkerLogs(cmd *cobra.Command, workerID string, lines int, inputs runtimepath.Inputs) error {
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return logsink.SafeReadError(fmt.Errorf("WORKER_ID is required"))
	}

	tailer, err := logtail.NewWithInputs(inputs)
	if err != nil {
		return logsink.SafeReadError(err)
	}
	source, _ := cmd.Flags().GetString("source")
	allowLegacy, _ := cmd.Flags().GetBool("allow-legacy")
	result, err := tailer.Read(workerID, lines, logsink.ReadOptions{AllowLegacy: allowLegacy, Source: source})
	if err != nil {
		if os.IsNotExist(err) {
			return logsink.SafeReadError(fmt.Errorf("no log for worker %q in runtime root %q; is it a headless worker started with `weft worker start -d`?", logsink.ReadDisplayValue(workerID), logsink.ReadDisplayValue(tailer.RuntimeRoot())))
		}
		return logsink.SafeReadError(err)
	}
	for _, warning := range result.Warnings {
		if _, err = fmt.Fprintln(cmd.ErrOrStderr(), warning); err != nil {
			return logsink.SafeReadError(err)
		}
	}
	_, err = cmd.OutOrStdout().Write(result.Data)
	return logsink.SafeReadError(err)
}

func init() {
	workerLogsCmd.Flags().Bool("allow-legacy", false, "read unmarked logs with current secrets and a warning; existing files remain unchanged")
	workerLogsCmd.Flags().String("source", "", "filter by fixed capture source (unknown includes legacy unlabeled lines)")
}
