package cli

// worker_start.go implements `weft worker start [-d/--detach]`, the first-class
// replacement for the retired daemon worker mode. Foreground is
// the default (attached; Ctrl-C stops it); `-d` daemonizes.
//
// It is the integration point for the Wave-1/2 worker-runtime siblings:
//   - internal/worker/runtimeregistry — the non-secret ~/.weft/runtime/workers
//     entry a worker records about itself, so `weft worker list/logs` can find it.
//   - internal/worker/logsink       — the redacting/rotating sink a headless
//     worker captures its stdout+stderr into (per the capture-boundary contract).
//   - internal/procidentity         — the PID-reuse-resistant identity recorded
//     in the entry and re-verified by the roster.
//   - internal/cli/cluster_gate.go  — the capability gate this command joins.
//
// SINGLE-WRITER PRINCIPLE: the worker PROCESS writes its OWN registry entry (it
// alone knows its true pid / kernel start-time / exe). Uniform for foreground and
// headless; there is no parent-write/child-remove race. The `-d` parent only
// owns the child until the registered, collector-ready attempt is committed.
//
// This file lives OUTSIDE the daemon_worker* import-boundary set on purpose, so
// it may import the runtimeregistry/logsink/procidentity host packages while the
// worker-mode driver stays free of them.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/redaction"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/logsink"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

const (
	// flagHeadlessWorkerID / flagHeadlessLogPath are the HIDDEN re-exec flags the
	// `-d` parent passes to the detached child so the child adopts the parent's
	// chosen id and log path. Their presence is how a process knows it is the
	// headless child rather than a fresh `worker start` invocation.
	flagHeadlessCohortParent = "headless-cohort-parent"
	flagHeadlessWorkerID     = "headless-worker-id"
	flagHeadlessLogPath      = "headless-log-path"
)

// workerStartReadyTimeout bounds how long the `-d` parent waits for the detached
// full startup attempt to reach commit. Rollback is separately bounded. A var so
// tests can shrink it.
var workerStartReadyTimeout = 5 * time.Second

// newRuntimeRegistry constructs the runtime registry from the invocation's
// captured runtime pool. It is a package var so tests can point it at a temp dir
// instead of the real ~/.weft/runtime/workers.
var newRuntimeRegistry = func(inputs runtimepath.Inputs) (*runtimeregistry.Registry, error) {
	return runtimeregistry.NewWithInputs(inputs)
}

// Keep ownership until the startup commit or cancellation has been resolved.
var spawnHeadlessWorker = spawnOwnedHeadlessWorker

var workerStartCmd = &cobra.Command{
	Use:   "start",
	Short: "Start a worker in this project",
	Long: "Run weft worker start to launch a worker that drains this project's task " +
		"queue. By default it runs in the FOREGROUND (attached to the terminal; " +
		"Ctrl-C stops it). Use -d/--detach to run it HEADLESS: it survives closing " +
		"the terminal, prints its worker id, records a runtime-registry entry " +
		"(visible in weft worker list), and captures its output to a redacted log " +
		"you can read with weft worker logs.",
	Args: cobra.NoArgs,
	RunE: unboundInvocation,
}

// runWorkerStart dispatches to the headless-child, detached-parent, or foreground
// path. The hidden headless flags take precedence: a process carrying them IS the
// detached child and must never re-detach.

func runWorkerStart(cmd *cobra.Command, inputs runtimepath.ProcessInputs) error {
	if collector, _ := cmd.Flags().GetBool(flagHeadlessLogCollector); collector {
		id, _ := cmd.Flags().GetString(flagHeadlessWorkerID)
		detached, _ := cmd.Flags().GetBool("detach")
		path, _ := cmd.Flags().GetString(flagHeadlessLogPath)
		if id != "" || detached || !filepath.IsAbs(path) {
			return errors.New("invalid collector boot arguments")
		}
		return runWorkerLogCollector(path, logsink.Options{})
	}

	if headlessID, _ := cmd.Flags().GetString(flagHeadlessWorkerID); headlessID != "" {
		logPath, _ := cmd.Flags().GetString(flagHeadlessLogPath)
		return runHeadlessWorkerChild(cmd, headlessID, logPath, inputs.Paths)
	}
	if detach, _ := cmd.Flags().GetBool("detach"); detach {
		return runWorkerStartDetached(cmd, inputs)
	}
	return runWorkerStartForeground(cmd, inputs.Paths)
}

// runWorkerStartForeground runs the worker loop in THIS process, attached to the
// terminal. runWorkerMode installs the SIGINT/SIGTERM handler, so Ctrl-C shuts it
// down cleanly. The runtime-registry entry is best-effort: it is bookkeeping, so
// a missing $HOME warns rather than blocking a foreground worker.

func runWorkerStartForeground(cmd *cobra.Command, inputs runtimepath.Inputs) error {
	location := projectFor(runtimepath.CaptureProcess())
	root := location.root
	closeScope, scopeErr := maintenanceCommandScope(cmd, root, "worker", inputs)
	if scopeErr != nil {
		return scopeErr
	}
	defer closeScope()
	id, err := workerID()
	if err != nil {
		return err
	}
	startupReg, regErr := newRuntimeRegistry(inputs)
	if regErr == nil {
		if err := admitWorkerGenerated(startupReg, id, runtimeregistry.ModeForeground, ""); err != nil {
			return err
		}
	} else {
		if err := redaction.Issued.AdmitForGenerated([]string{id}, redaction.EnvValues(os.Environ())...); err != nil {
			return err
		}
	}

	if silent, _ := cmd.Flags().GetBool("silent"); !silent {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	}

	cfg, verbosity, err := loadWorkerStartConfig(cmd, root)
	if err != nil {
		return err
	}
	if err := requireProjectRoot(root); err != nil {
		return err
	}
	if err := location.prepareWrite(); err != nil {
		return err
	}

	// Record the worker via runWorkerMode's readiness hook so the entry reflects a
	// worker that actually started. The write is best-effort here: a foreground
	// worker's product is the running loop, so a registry hiccup warns rather than
	// blocking startup.
	var onReady func() error
	if reg := startupReg; regErr != nil {
		slog.Warn("worker runtime registry unavailable; foreground worker not recorded", "error", regErr)
	} else {
		defer func() { _ = reg.Remove(id) }()
		onReady = func() error {
			if werr := writeSelfEntry(reg, id, runtimeregistry.ModeForeground, ""); werr != nil {
				var unsafe *redaction.UnsafeGeneratedOutputError
				if errors.As(werr, &unsafe) {
					return werr
				}
				slog.Warn("failed to record foreground worker in runtime registry", "error", werr)
			}
			return nil
		}
	}

	return runWorkerMode(cmd, cfg, root, verbosity, id, onReady, inputs)
}

// runWorkerStartDetached owns a startup transaction: one deadline, commit or
// verified cancellation. Registry visibility alone never authorizes execution.

func runWorkerStartDetached(cmd *cobra.Command, inputs runtimepath.ProcessInputs) error {
	location := projectFor(inputs)
	root := location.root
	closeScope, scopeErr := maintenanceCommandScope(cmd, root, "starter", inputs.Paths)
	if scopeErr != nil {
		return scopeErr
	}
	defer closeScope()
	deadline := time.Now().Add(workerStartReadyTimeout)
	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	startupCtx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()

	// Derive the complete identity/name plan without effects. Admission precedes
	// configuration/plugin/provisioner work, spawning, and every creating path.
	id, err := workerID()
	if err != nil {
		return err
	}
	reg, err := newRuntimeRegistry(inputs.Paths)
	if err != nil {
		return fmt.Errorf("open worker runtime registry: %w", err)
	}
	logPath := filepath.Join(reg.BaseDir(), id+".log")
	if err := admitWorkerGenerated(reg, id, runtimeregistry.ModeHeadless, logPath); err != nil {
		return err
	}
	cfg, verbosity, err := loadWorkerStartConfig(cmd, root)
	if err != nil {
		return err
	}
	if err := requireProjectRoot(root); err != nil {
		return err
	}
	if err := location.prepareWrite(); err != nil {
		return err
	}
	if _, err := prepareWorkerExecution(startupCtx, cfg, root, id, verbosity); err != nil {
		return err
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable for detached worker: %w", err)
	}
	cwd := inputs.WorkingDir
	if inputs.WorkingDirErr != nil {
		return fmt.Errorf("resolve working directory for detached worker: %w", inputs.WorkingDirErr)
	}

	if startupCtx.Err() != nil {
		return startupCtx.Err()
	}
	pending, pendingErr := maintenance.PrepareHostStart(startupCtx, root, "worker-start", inputs.Paths)
	if pendingErr != nil {
		return pendingErr
	}
	started := false
	defer func() {
		if !started {
			if e := pending.NotStarted(context.Background()); e != nil {
				slog.Error("pending start close failed", "error", e)
			}
		}
	}()
	childArgs := append(buildHeadlessArgs(cmd, id, logPath), "--"+flagHeadlessCohortParent, pending.ID())
	launched, err := spawnHeadlessWorker(exe, childArgs, cwd, deadline, inputs)
	if err != nil {
		return fmt.Errorf("spawn detached worker: %w", err)
	}
	started = true
	if err = launched.awaitAndCommit(startupCtx); err != nil {
		cleanupErr := launched.abort()
		return errors.Join(fmt.Errorf("detached worker %s (pid %d) did not become ready: %w; check its log with 'weft worker logs %s'%s", id, launched.pid, err, id, credentialRefreshGuidance(logPath)), cleanupErr)
	}
	if handoffErr := pending.HandOff(startupCtx, launched.pid); handoffErr != nil {
		// A legacy or unclassified child retains the pending denial. Startup is not
		// drain evidence, and the coordinator cannot proceed with this record live.
		slog.Error("worker start retains unproven enrollment", "error", handoffErr)
	}
	if err = launched.release(); err != nil {
		return fmt.Errorf("worker %s committed; release failed: %w", id, err)
	}

	_, err = fmt.Fprintln(cmd.OutOrStdout(), id)
	if err != nil {
		return fmt.Errorf("worker %s committed; reporting failed: %w", id, err)
	}
	return nil
}

// writeCollectorIdentity uses the same canonical birth token as execproc.ProcessIdentity.
func (b *headlessStartup) writeCollectorIdentity(pid int, birth time.Time) error {
	return b.writeStatus(fmt.Sprintf("COLLECTOR %d %s\n", pid, timefmt.Format(birth)))
}

// runHeadlessWorkerChild is the detached child: it sets up output capture FIRST
// (so nothing is lost), records its own registry entry (the parent's readiness
// ack), then runs the worker loop. The entry is reaped on clean exit; the capture
// is drained and closed LAST.

func runHeadlessWorkerChild(cmd *cobra.Command, id, logPath string, inputs runtimepath.Inputs) (err error) {
	if logPath == "" {
		return fmt.Errorf("internal: headless worker requires a log path")
	}
	parent, _ := cmd.Flags().GetString(flagHeadlessCohortParent)
	previous := cmd.Context()
	root := projectRoot()
	cohortCtx, finish, scopeErr := maintenance.StartHostChild(previous, root, "worker", parent, inputs)
	if scopeErr != nil {
		return scopeErr
	}
	cmd.SetContext(cohortCtx)
	defer func() { cmd.SetContext(previous); finishMaintenanceScope(finish) }()
	if root == "" {
		if _, _, configErr := loadWorkerStartConfig(cmd, root); configErr != nil {
			return configErr
		}
		return requireProjectRoot(root)
	}

	startupReg, regErr := newRuntimeRegistry(inputs)
	if regErr != nil {
		return regErr
	}
	if err := admitWorkerGenerated(startupReg, id, runtimeregistry.ModeHeadless, logPath); err != nil {
		return err
	}
	boot := activeHeadlessStartup
	if boot == nil {
		return errors.New("headless worker requires startup descriptors")
	}
	defer boot.finish()
	ctx, cancel := context.WithCancelCause(boot.ctx)
	defer cancel(nil)
	cmd.SetContext(ctx)
	if err = boot.writeStatus("COLLECTOR_STARTING " + boot.attempt + "\n"); err != nil {
		return err
	}
	captureCtx, cancelCapture := context.WithDeadline(ctx, boot.deadline)
	capture, err := startCaptureContext(captureCtx, logPath)
	cancelCapture()
	if err != nil {
		return fmt.Errorf("start headless worker log capture: %w", err)
	}
	// Registered FIRST so it runs LAST: the sink must stay open until every other
	// deferred step (including the error log below) has written through it.
	stopSupervision := capture.superviseCapture(cancel)
	defer func() { err = errors.Join(err, capture.Close(), stopSupervision()) }()
	if err := routeHeadlessCommandOutput(cmd, capture.client); err != nil {
		return err
	}

	identity, probeErr := procidentity.Probe(capture.cmd.Process.Pid)
	if probeErr != nil {
		return probeErr
	}
	if err = boot.writeCollectorIdentity(capture.cmd.Process.Pid, identity.StartedAt); err != nil {
		return err
	}
	// Registered after capture.Close so it runs BEFORE it: a startup error returned
	// after capture setup would otherwise be printed by the CLI to the already-closed
	// fd 2 and lost. Logging it here routes it through the still-open sink so
	// `weft worker logs <id>` can explain why a detached worker failed to start.
	defer func() {
		if err != nil {
			slog.Error("headless worker exited with error", "worker_id", id, "error", err)
		}
	}()

	cfg, verbosity, cfgErr := loadWorkerStartConfig(cmd, root)
	if cfgErr != nil {
		return cfgErr
	}

	reg := startupReg
	defer func() { _ = reg.Remove(id) }()

	// The entry is published by runWorkerMode's readiness hook, so it appears only
	// once registration succeeds. The callback then blocks execution until the
	// parent's explicit startup COMMIT; registry visibility alone is not acceptance.
	return runWorkerMode(cmd, cfg, root, verbosity, id, func() error {
		if err := boot.check(); err != nil {
			return err
		}
		if err := writeSelfEntry(reg, id, runtimeregistry.ModeHeadless, logPath); err != nil {
			return err
		}
		return boot.ready()
	}, inputs)
}

// Both Cobra writers accept byte streams from multiple callers.
func routeHeadlessCommandOutput(cmd *cobra.Command, client *logsink.CaptureClient) error {
	out, err := client.Open("diagnostic")
	if err != nil {
		return err
	}
	stderr, err := client.Open("diagnostic")
	if err != nil {
		_ = out.Close()
		return err
	}
	cmd.SetOut(out)
	cmd.SetErr(stderr)
	return nil
}

// buildHeadlessArgs constructs the argv for the detached child re-exec: the
// worker start subcommand, the hidden id/log-path flags, and a passthrough of the
// operator-facing knobs that affect worker behavior.
func buildHeadlessArgs(cmd *cobra.Command, id, logPath string) []string {
	args := []string{
		"worker", "start",
		"--" + flagHeadlessWorkerID, id,
		"--" + flagHeadlessLogPath, logPath,
	}
	if v, _ := cmd.Flags().GetString("config"); v != "" {
		args = append(args, "--config", v)
	}
	if v, _ := cmd.Flags().GetBool("skip-permissions"); v {
		args = append(args, "--skip-permissions")
	}
	if v, _ := cmd.Flags().GetBool("quiet"); v {
		args = append(args, "--quiet")
	}
	if v, _ := cmd.Flags().GetBool("verbose"); v {
		args = append(args, "--verbose")
	}
	return args
}

// loadWorkerStartConfig resolves the daemon config + executor verbosity for a
// worker start invocation, mirroring the config/verbosity handling the retired
// daemon worker-mode branch performed.
func loadWorkerStartConfig(cmd *cobra.Command, root string) (*daemon.Config, executor.Verbosity, error) {
	if _, err := redaction.Environment(os.Environ()); err != nil {
		return nil, executor.VerbosityDefault, err
	}
	configPath, _ := cmd.Flags().GetString("config")
	cfg, err := loadDaemonConfig(root, configPath)
	if err != nil {
		return nil, executor.VerbosityDefault, err
	}
	if _, err := validateWorkerStartupConfig(cfg, root); err != nil {
		return nil, executor.VerbosityDefault, err
	}
	if skip, _ := cmd.Flags().GetBool("skip-permissions"); skip {
		t := true
		cfg.Worker.SkipPermissions = &t
	}
	verbosity := executor.VerbosityDefault
	if verbose, _ := cmd.Flags().GetBool("verbose"); verbose {
		verbosity = executor.VerbosityVerbose
	} else if quiet, _ := cmd.Flags().GetBool("quiet"); quiet {
		verbosity = executor.VerbosityQuiet
	}
	return cfg, verbosity, nil
}

// writeSelfEntry records this process as a worker in the runtime registry. It
// derives the PID-reuse-resistant identity (start-time + exe) from procidentity
// so the roster's later verification compares against the same source; on an
// unsupported platform it records a best-effort exe and leaves StartedAt zero
// (the roster renders such an entry "unknown", never a false "alive").
func selfEntry(id string, mode runtimeregistry.Mode, logPath string) runtimeregistry.Entry {
	cwd, _ := os.Getwd()
	entry := runtimeregistry.Entry{
		WorkerID:    id,
		PID:         os.Getpid(),
		Mode:        mode,
		LogPath:     logPath,
		Cwd:         cwd,
		ProjectRoot: findProjectRoot(),
	}
	if ident, err := procidentity.Probe(os.Getpid()); err == nil {
		entry.StartedAt = ident.StartedAt
		entry.Exe = ident.Exe
	} else if exe, e := os.Executable(); e == nil {
		entry.Exe = exe
	}
	return entry
}

func writeSelfEntry(reg *runtimeregistry.Registry, id string, mode runtimeregistry.Mode, logPath string) error {
	return reg.Write(selfEntry(id, mode, logPath))
}

// admitWorkerGenerated builds one startup inventory: identity, log/crash/
// rotation/generation siblings, registry entry/temp/lock paths and their
// basenames, original closed-record fields and exact encoded identity metadata.
// The child repeats admission for its own process identity before capture starts.
func admitWorkerGenerated(reg *runtimeregistry.Registry, id string, mode runtimeregistry.Mode, logPath string) error {
	entry := selfEntry(id, mode, logPath)
	names := reg.GeneratedPaths(id)
	if logPath != "" {
		names = append(names, logsink.GeneratedPaths(logPath, logsink.DefaultMaxBackups)...)
	}
	fields, err := runtimeregistry.GeneratedEntryValues(entry)
	if err != nil {
		return err
	}
	names = append(names, fields...)
	return redaction.Issued.AdmitForGenerated(names, redaction.EnvValues(os.Environ())...)
}

// credentialLogReadLimit bounds the parent-side log read on a failed readiness
// wait. The credential failure is written during startup, before the poll loop,
// so it is in the prefix. Do not slurp an unbounded log.
const credentialLogReadLimit = 64 << 10

// credentialRefreshGuidance returns an operator sentence when the child's log
// shows a non-recoverable credential refresh, and "" otherwise. `weft worker
// refresh` rotates a stored credential; it does not fix a 401 on that refresh.
// The remedy is re-registration. A missing or empty log omits the hint.
func credentialRefreshGuidance(logPath string) string {
	f, err := os.Open(logPath)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	buf, err := io.ReadAll(io.LimitReader(f, credentialLogReadLimit))
	if err != nil || len(buf) == 0 {
		return ""
	}
	if !nonRecoverableCredentialFailure(string(buf)) {
		return ""
	}
	return "; credential cannot be refreshed; `weft worker refresh` will not fix this; re-register with `weft worker register`"
}

// nonRecoverableCredentialFailure matches the fail-fast heartbeat wrap, not a
// bare 401 that could be an unrelated log line.
func nonRecoverableCredentialFailure(text string) bool {
	if !strings.Contains(text, "401") {
		return false
	}
	return strings.Contains(text, "refresh status") || strings.Contains(text, "validate pre-registered worker credential")
}
