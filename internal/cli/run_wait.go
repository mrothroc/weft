package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

var runWaitCmd = newRunWaitCommand()

func newRunWaitCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "wait <run-id>", Short: "Wait for a local ad hoc run and print its terminal outcome", Long: `Wait for a local ad hoc run in the dispatch runtime and source root.
Reconcile any verified late completion and return the current terminal outcome and exit status.
Unknown runs exit 10, wait timeout exits 11, and interruption exits 130.
Unavailable records and invalid durations exit 2. Waiting never cancels the run.`, Args: cobra.ExactArgs(1), RunE: unboundInvocation}
	cmd.Flags().String("root", "", "source root used for dispatch (defaults to the current project)")
	cmd.Flags().String("timeout", "", "positive wait duration (e.g. 45s or 10m), unlimited if omitted")
	return cmd
}

type runWaitError struct {
	Reason string
	Code   int
	Cause  error
}

func (e *runWaitError) ExitCode() int { return e.Code }
func (e *runWaitError) Unwrap() error { return e.Cause }
func (e *runWaitError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", e.Reason, e.Cause)
	}
	return e.Reason
}

// runWaitSignalReady is nil in production, where it is never called. The
// child-process test harness sets it to record that the signal handler is
// installed, so a test never delivers a signal before NotifyContext returned.
var runWaitSignalReady func()

func runWait(cmd *cobra.Command, args []string, inputs runtimepath.ProcessInputs) error {
	id := args[0]
	if strings.TrimSpace(id) == "" {
		return &runWaitError{"invalid_run_id", 2, nil}
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if runWaitSignalReady != nil {
		runWaitSignalReady()
	}
	if cmd.Flags().Changed("timeout") {
		raw, _ := cmd.Flags().GetString("timeout")
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return &runWaitError{"invalid_wait_timeout", 2, errors.New("--timeout requires a positive duration")}
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}
	root, _ := cmd.Flags().GetString("root")
	if root == "" {
		root = projectRoot()
	}
	view, err := waitForRun(ctx, inputs, root, id)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &runWaitError{"wait_timeout", 11, ctx.Err()}
	case ctx.Err() != nil:
		return &DispatchExitError{Outcome: "interrupted", Code: 130, Cause: fmt.Errorf("wait interrupted: %w", context.Cause(ctx))}
	case errors.Is(err, dispatch.ErrRunUnknown):
		return &runWaitError{"run_unknown", 10, fmt.Errorf("no ad hoc run %q", id)}
	case err != nil:
		return &runWaitError{"outcome_unavailable", 2, err}
	}
	if err = dispatchWriteText(cmd.OutOrStdout(), runTerminalLine(id, *view)); err != nil {
		return &runWaitError{"wait_output_error", 2, err}
	}
	if view.Code != 0 {
		return &DispatchExitError{Outcome: view.Outcome, Code: view.Code}
	}
	return nil
}

func waitForRun(ctx context.Context, process runtimepath.ProcessInputs, root, id string) (*dispatch.RunTerminal, error) {
	inputs := process.Paths
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	resolved, err := adhocstate.Resolve(ctx, inputs, absolute)
	if err != nil {
		return nil, err
	}
	layout, err := inputs.Layout()
	if err != nil {
		return nil, err
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		view, err := dispatch.ReadRunOutcome(layout, resolved.StoreRoot, resolved.SourceRoot, id, outcomeProducerBusy)
		if errors.Is(err, dispatch.ErrRunUnknown) {
			return nil, missingRunOutcome(ctx, resolved.StoreRoot, id)
		}
		if err == nil && view != nil && view.Code == 8 && canReconcileRun(process, resolved) {
			if err = dispatch.ReconcileLateComplete(ctx, inputs, resolved.SourceRoot, resolved.StoreRoot, id, app.OpenAdhocRecoverySession); err != nil {
				return nil, err
			}
			return dispatch.ReadRunOutcome(layout, resolved.StoreRoot, resolved.SourceRoot, id, outcomeProducerBusy)
		}
		if err != nil || view != nil {
			return view, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// The reader never creates a lock file. Close releases a successful probe
// after ReadRunOutcome rechecks publication under the lock.
func outcomeProducerBusy(file *os.File) (bool, error) {
	err := trySchedulerFileLock(file)
	if errors.Is(err, errSchedulerLockBusy) {
		return true, nil
	}
	return false, err
}

// Legacy records can establish that the ID existed, but even a confirmed
// operation lacks cleanup and presentation errors. Never guess an exit code.
func missingRunOutcome(ctx context.Context, store, id string) error {
	db := filepath.Join(store, storepaths.DirName, storepaths.DaemonDBFileName)
	terminal, err := adhoclease.InspectTerminal(ctx, db, id)
	if err != nil {
		return err
	}
	if terminal.Attempt == 0 {
		terminal, err = runstate.New(db).InspectTerminal(ctx, id)
		if err != nil {
			return err
		}
	}
	if terminal.Attempt != 0 {
		return errors.New("run has retained evidence only, use run inspect")
	}
	return dispatch.ErrRunUnknown
}
