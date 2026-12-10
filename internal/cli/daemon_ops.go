// daemon_ops.go holds the tombstone for the retired user-facing `daemon`
// command noun. The release "Worker CLI + MCP redesign" promoted the two real
// roles to top-level nouns — `weft worker` and `weft scheduler` — and retired
// `daemon` as a user-facing word (no back-compat alias). The former
// subcommands are gone: the worker mode is now `weft worker start` (add -d to
// detach), the scheduler mode is now `weft scheduler start`, `daemon status` ->
// `weft scheduler status`, `daemon workers` -> `weft worker list`, and the
// `daemon costs`/`daemon scale` surfaces live on the MCP `daemon` tool
// (`daemon action=costs|scale`). The neutral helpers that the old command
// shared moved to process_signal.go (PID/signal primitives) and
// daemon_engine.go (worker-engine plumbing).
//
// The `daemon` word SURVIVES as the internal protocol/component name (the
// `daemon:*` gate capabilities, internal/daemon, the internal/cli/daemon_*.go
// runtime, and the MCP `daemon` tool). Only the user-facing command is retired.
package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

// daemonCmd is a hidden tombstone for the retired `daemon` command noun. It is
// Hidden (absent from --help + completion) and carries NO subcommands and NO
// flags, so any invocation — bare `weft daemon` or any former subcommand path —
// routes through cobra.ArbitraryArgs to the same
// removed-command error that points at the replacements. It never dispatches to
// any behaviour: this is a tombstone, not a back-compat alias or a passthrough.
// Cobra's built-in unknown-command error cannot name `weft worker`/
// `weft scheduler`, which is why the command is kept solely to emit guidance.
var daemonCmd = &cobra.Command{
	Use:    "daemon",
	Hidden: true,
	Args:   cobra.ArbitraryArgs,
	// ArbitraryArgs lets any former positional path (the old start/costs/
	// status/workers/scale subcommands) reach RunE; FParseErrWhitelist.
	// UnknownFlags makes cobra IGNORE the retired flags (the old mode/detach/
	// json/by flags, …) instead of failing with a bare "unknown flag" error —
	// so every former invocation, flag-bearing or not, lands on the
	// removed-command guidance.
	FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
	RunE: func(_ *cobra.Command, _ []string) error {
		return fmt.Errorf(
			"the 'daemon' command has been removed: run 'weft worker start' " +
				"(add -d to run it detached) to run a worker, or " +
				"'weft scheduler start' to run the dependency-frontier scheduler",
		)
	},
}

func init() {
	rootCmd.AddCommand(daemonCmd)
}
