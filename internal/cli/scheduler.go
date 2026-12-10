// scheduler.go defines the top-level `weft scheduler` cluster (start + status),
// which replaces the retired daemon scheduler mode. The scheduler
// is the dependency-frontier automation: it computes the live task frontier and
// auto-progresses work, a different execution model from the queue-draining
// worker. It exists only where a daemon provider advertises
// daemon:scheduler-frontier — the local backend does; the cloud backend does not
// (cloud runs frontier orchestration remotely). Both subcommands are therefore
// gated through the shared capability seam (cluster_gate.go, RegisterCapability-
// GatedCommand): present under the local backend, hidden + erroring under cloud.
//
// This file REPOINTS the existing scheduler orchestration; it does NOT
// reimplement the loop. `scheduler start` reuses loadDaemonConfig / cfg.Validate
// / printConfigSummary and hands off to runSchedulerMode (daemon_scheduler.go),
// the unchanged automation that writes the PID file and drives the DaemonRunner.
package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// schedulerCmd is the parent of the scheduler cluster. It carries no RunE of its
// own; `scheduler start` / `scheduler status` do the work. When the active
// daemon provider does not advertise daemon:scheduler-frontier both children are
// gated away and pruneFullyGatedParents hides this parent with an "unavailable"
// guard.
var schedulerCmd = &cobra.Command{
	Use:   "scheduler",
	Short: "Run the dependency-frontier scheduler",
	Long: `Manage the weft dependency-frontier scheduler.

The scheduler computes the live task dependency frontier and auto-progresses
work — distinct from a worker, which drains an explicitly enqueued queue. It is
available only when the active daemon provider advertises
daemon:scheduler-frontier.`,
}

// schedulerStartCmd runs the scheduler in the foreground. It replaces the
// retired daemon scheduler mode.
var schedulerStartCmd = &cobra.Command{
	Use:   "start",
	Short: "Start the dependency-frontier scheduler in the foreground",
	Long: `Start the weft scheduler in the foreground. It loads the daemon config,
computes the dependency frontier, and dispatches ready tasks to configured
executors until interrupted (Ctrl-C / SIGTERM drains and exits).`,
	RunE: unboundInvocation,
}

// schedulerStatusCmd reports whether the scheduler is running, from the PID file
// the scheduler writes on start.
var schedulerStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show scheduler status",
	Long:  "Display scheduler running state and PID, read from the scheduler PID file.",
	RunE:  runSchedulerStatus,
}

func init() {
	rootCmd.AddCommand(schedulerCmd)

	// `scheduler start` carries the same config-facing flags the scheduler half
	// of the former daemon command used, so operators keep an identical config workflow.
	schedulerStartCmd.Flags().String("config", "", "path to daemon config file (default: .weft/daemon.yaml)")
	schedulerStartCmd.Flags().Bool("dry-run", false, "validate config and print summary without starting")
	schedulerStartCmd.Flags().Bool("generate-config", false, "write default config file and exit")
	schedulerStartCmd.Flags().Bool("silent", false, "suppress log output (default: logs to stderr)")
	schedulerCmd.AddCommand(schedulerStartCmd)

	schedulerStatusCmd.Flags().Bool("json", false, "output status as JSON")
	schedulerCmd.AddCommand(schedulerStatusCmd)

	// Gate BOTH leaves on daemon:scheduler-frontier. Gating the children (not
	// just the parent) is required: cobra dispatches `scheduler start` to the
	// child, bypassing the parent RunE — a parent-only gate would leave the
	// child runnable. With both children gated, applyClusterCapabilityGates
	// (root.go Execute) hides+blocks them under a backend that does not
	// advertise scheduler-frontier (cloud), and pruneFullyGatedParents then
	// hides the `scheduler` parent. The local backend advertises the capability,
	// so the cluster is present in OSS.
	RegisterCapabilityGatedCommand(schedulerStartCmd, "daemon:scheduler-frontier")
	RegisterCapabilityGatedCommand(schedulerStatusCmd, "daemon:scheduler-frontier")
}

// runSchedulerStart is the scheduler half of the former runDaemonStart. It
// orchestrates config resolution and hands off to runSchedulerMode (the
// unchanged dependency-frontier automation) — the scheduler loop itself is NOT
// reimplemented here.

func runSchedulerStart(cmd *cobra.Command, _ []string, inputs runtimepath.Inputs) error {
	// Scheduler logs to stderr at Info by default (louder than the CLI default of
	// Error, so a foreground run shows progress). --silent suppresses it. An
	// explicit WEFT_LOG_LEVEL still wins, so an operator can raise the level to
	// debug or lower it to warn without editing the command.
	silent, _ := cmd.Flags().GetBool("silent")
	if !silent {
		level := slog.LevelInfo
		if envLevel := os.Getenv("WEFT_LOG_LEVEL"); envLevel != "" {
			_ = level.UnmarshalText([]byte(envLevel))
		}
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
	}

	root := projectRoot()
	generateConfig, _ := cmd.Flags().GetBool("generate-config")
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	configPath, _ := cmd.Flags().GetString("config")

	// --generate-config: write default config and exit.
	if generateConfig {
		if err := requireProjectRoot(root); err != nil {
			return err
		}
		if err := boundProject().prepareWrite(); err != nil {
			return err
		}
		return daemon.GenerateDefault(root)
	}

	cfg, err := loadDaemonConfig(root, configPath)
	if err != nil {
		return err
	}

	// The scheduler requires configured executors to dispatch to.
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("invalid daemon config: %w", err)
	}
	if err := requireProjectRoot(root); err != nil {
		return err
	}

	// --dry-run: print summary and exit without writing a PID file or starting.
	if dryRun {
		printConfigSummary(cfg)
		fmt.Println("Config is valid.")
		return nil
	}

	if err := boundProject().prepareWrite(); err != nil {
		return err
	}
	return runSchedulerMode(cmd, cfg, root, inputs)
}

// runSchedulerStatus reports the scheduler's running state from its PID file
// (the same .weft/daemon.pid runSchedulerMode writes). Liveness is checked via
// isProcessAliveFn (Signal(0)); a stale PID file is reported as stopped and left
// for the next startup to replace under its lock. Status never removes the file.
func runSchedulerStatus(cmd *cobra.Command, _ []string) error {
	jsonOutput, _ := cmd.Flags().GetBool("json")
	out := cmd.OutOrStdout()

	pidPath := pidFilePath()
	pid, err := readPIDFile(pidPath)
	if err != nil {
		// No PID file or unreadable — scheduler not running.
		return writeSchedulerStatus(out, jsonOutput, false, 0, "Scheduler is not running.\n")
	}

	if !isProcessAliveFn(pid) {
		// This stale snapshot may precede a successor publication. Never delete it.
		return writeSchedulerStatus(out, jsonOutput, false, 0, fmt.Sprintf("Scheduler is not running; stale pid file at %s, pid %d not alive.\n", pidPath, pid))
	}

	if jsonOutput {
		return encodeSchedulerStatusJSON(out, "running", pid)
	}
	if _, err := fmt.Fprintf(out, "Scheduler is running.\n  PID: %d\n", pid); err != nil {
		return err
	}
	return nil
}

// writeSchedulerStatus renders the stopped/running text-or-JSON status. Kept
// small so both the not-running branches share one exit point.
func writeSchedulerStatus(out io.Writer, jsonOutput, running bool, pid int, text string) error {
	if jsonOutput {
		state := "stopped"
		if running {
			state = "running"
		}
		return encodeSchedulerStatusJSON(out, state, pid)
	}
	_, err := fmt.Fprint(out, text)
	return err
}

// encodeSchedulerStatusJSON writes the {state,pid} status object. pid<=0 renders
// as null so a stopped scheduler carries no stale PID.
func encodeSchedulerStatusJSON(out io.Writer, state string, pid int) error {
	result := map[string]any{"state": state, "pid": nil}
	if pid > 0 {
		result["pid"] = pid
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(result)
}
