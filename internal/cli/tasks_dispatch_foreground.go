package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"wefthq.dev/weft/core/executor"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

var errDispatchAppUninitialized = errors.New("task dispatch unavailable: application is not initialized")

type foregroundServiceProvider interface {
	ForegroundDispatchService(func(executor.EventSink) executor.EventSink) *dispatch.Service
}

func runTasksForeground(cmd *cobra.Command, args []string, supplied ...runtimepath.ProcessInputs) error {
	format, _ := cmd.Flags().GetString("output-format")
	if format != "text" && format != "json" {
		return renderDispatchOutcome(cmd.OutOrStdout(), dispatch.DispatchOutcome{}, dispatch.InvalidAdhocInput(errors.New("--output-format must be text or json")))
	}
	stageRange, err := stageRangeFromFlags(cmd)
	if err != nil {
		return renderDispatchAs(format, cmd.OutOrStdout(), dispatch.DispatchOutcome{}, err)
	}
	params, err := dispatchParamsFromFlags(cmd, args)
	if err != nil {
		return renderDispatchAs(format, cmd.OutOrStdout(), dispatch.DispatchOutcome{}, dispatch.InvalidAdhocInput(err))
	}
	if stageRange != nil && params.TaskID == "" {
		return renderDispatchAs(format, cmd.OutOrStdout(), dispatch.DispatchOutcome{}, &worker.RangeError{Reason: "RANGE_TASK_REQUIRED"})
	}
	for _, name := range []string{"project-id", "target", "target-root", "provider-options"} {
		if cmd.Flags().Changed(name) {
			return renderDispatchAs(format, cmd.OutOrStdout(), dispatch.DispatchOutcome{}, dispatch.InvalidAdhocInput(fmt.Errorf("--%s is a pool-only option", name)))
		}
	}
	root := params.Root
	if root == "" {
		root = projectRoot()
	}
	root, err = filepath.Abs(root)
	if err == nil {
		root, err = filepath.EvalSymlinks(root)
	}
	if err != nil {
		return renderDispatchAs(format, cmd.OutOrStdout(), dispatch.DispatchOutcome{}, err)
	}
	params.Root = root
	ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer cancel()
	display, err := newDispatchOutput(ctx, cmd.OutOrStdout(), cancel)
	if err != nil {
		// A foreground run requires a usable display before admission. Leave
		// stdout untouched; the root error reporter delivers this refusal on stderr.
		terminal := strings.TrimSuffix(dispatchDiagnosticLine(dispatchTerminalLine("refused", 2, "", "none", ""), dispatch.DispatchOutcome{}, err), "\n")
		return &DispatchExitError{Outcome: "refused", Code: 2, Cause: fmt.Errorf("output unavailable: %w\n%s", err, terminal)}
	}
	defer func() { _ = display.Close() }()
	invoker, err := tasksDispatchInvokerFactory()
	var closeApp func() error
	var foregroundApp *app.App
	if errors.Is(err, errDispatchAppUninitialized) {
		roots, rootErr := plugin.NewLeaseRootRegistry()
		if rootErr != nil {
			return rootErr
		}
		defer roots.Close()
		ctx = coreplugin.WithLeaseRootRegistrar(ctx, roots)

		foregroundApp, err = newForegroundApp(ctx, root, supplied...)
		if err == nil {
			invoker = foregroundApp.DaemonTool()
			closeApp = foregroundApp.Close
		}
	}
	var result dispatch.DispatchOutcome
	if err == nil {
		provider, ok := invoker.(foregroundServiceProvider)
		if !ok {
			err = errors.New("typed foreground dispatch composition unavailable")
		} else {
			wrap := display.wrap
			if format == "json" {
				wrap = func(base executor.EventSink) executor.EventSink { return base }
			}
			service := provider.ForegroundDispatchService(wrap)
			if service == nil {
				err = errors.New("foreground dispatch service unavailable")
			} else {
				ctx = executor.WithTerminalTimingLogger(ctx, newCLILogger(slog.LevelInfo))
				result, err = service.Dispatch(ctx, dispatch.DispatchInput{
					FixBase: params.fixBase, FixFeedback: params.fixFeedback, ClaimHandoff: params.handoff, Foreground: true, Placement: "adhoc", StageRange: stageRange,
					RunTimeout: params.RunTimeout, CommitIdentity: params.CommitIdentity,
					EnqueueInput: dispatch.EnqueueInput{
						AdmissionKey: params.AdmissionKey, TaskID: params.TaskID, Prompt: params.Prompt,
						Executor: params.Executor, Model: params.Model, Root: params.Root,
						Workflow: params.Workflow, Force: params.Force,
					},
				})
			}
		}
	}
	// Resolve the serving tasks tool's declared actions from the already loaded
	// catalog; rendering must never probe the plugin. A missing app (test-injected
	// invoker) fails closed so no command the plugin lacks is ever printed.
	declaresGateEvaluations := false
	if foregroundApp != nil {
		declaresGateEvaluations = taskToolDeclaresAction(foregroundApp.ActiveBundleTools(), gateEvaluationsAction)
	} else if cliApp != nil {
		declaresGateEvaluations = taskToolDeclaresAction(cliApp.ActiveBundleTools(), gateEvaluationsAction)
	}
	renderOptions := dispatchRenderOptions{gateEvaluationsActionDeclared: declaresGateEvaluations}
	display.finish()
	if closeApp != nil {
		err = errors.Join(err, closeApp())
	}
	if outputErr := display.failure(); outputErr != nil {
		_, code := classifyDispatch(result, err)
		var drain *dispatchDrainError
		if code != 8 && (code != 130 || !errors.As(outputErr, &drain)) {
			err = &dispatchPresentationError{Err: errors.Join(err, outputErr)}
		}
	}
	return renderDispatchAs(format, dispatchFinalWriter{display}, result, err, renderOptions)
}

type dispatchPresentationError struct{ Err error }

func (e *dispatchPresentationError) Error() string { return e.Err.Error() }
func (e *dispatchPresentationError) Unwrap() error { return e.Err }

type dispatchFinalWriter struct{ output *dispatchOutput }

func (w dispatchFinalWriter) Write(p []byte) (int, error) {
	text := string(p)
	if err := w.output.write(text); err != nil {
		return 0, fmt.Errorf("foreground output unavailable (dropped_live_events=%d): %w", w.output.dropped.Load(), err)
	}
	return len(p), nil
}

const gateEvaluationsAction = "list_gate_evaluations"

// taskToolDeclaresAction reports whether the active plugin serving the tasks
// tool declares the named action in its loaded tool schema. The CLI command
// surface is generated from that schema, so an undeclared action is not a
// callable command.
func taskToolDeclaresAction(tools []app.ActiveBundleTool, action string) bool {
	for _, tool := range tools {
		if tool.Name != "tasks" || tool.Blocked != nil {
			continue
		}
		if _, ok := tool.ActionSchemas[action]; ok {
			return true
		}
	}
	return false
}

func newForegroundApp(ctx context.Context, sourceRoot string, supplied ...runtimepath.ProcessInputs) (*app.App, error) {
	if len(supplied) == 0 {
		return nil, &InvocationInputsMissingError{Command: "tasks dispatch"}
	}
	// The app's project root is the run-state store root: for a non-project
	// source that is a keyed runtime directory, so the plugin store, strand id
	// and daemon.db never touch the source. The source stays the dispatch root.
	// Resolve only: the keyed directory is created later, after Service.Dispatch
	// runs the engine readiness preflight, so an unavailable engine creates
	// neither the source nor the runtime store.
	state, err := adhocstate.Resolve(ctx, supplied[0].Paths, sourceRoot)
	if err != nil {
		return nil, err
	}
	resolved, err := config.Resolve(state.StoreRoot)
	if err != nil {
		return nil, err
	}
	db := storepaths.ForProjectStore("", state.StoreRoot).ProjectDB()
	if explicitDBSelection() {
		db = dbPath()
	}
	registry := capability.New()
	registerCLICapabilities(registry)
	ctx = app.WithAdhocSourceRoot(app.WithCanonicalStorePolicy(ctx, true), state.SourceRoot)
	return app.NewWithContext(ctx, db, state.StoreRoot, resolved, nil, "", "", registry, true, false, explicitDBSelection(), supplied...)
}

func foregroundDispatchRequested(resolved commandResolution) bool {
	requested, _ := foregroundDispatchFormat(resolved)
	return requested
}

// Parse disposable values before boot; flags and the -- terminator retain
// Cobra/pflag semantics without changing the live command's flag state.
func foregroundDispatchFormat(resolved commandResolution) (bool, string) {
	if resolved.err != nil || resolved.cmd != tasksDispatchCmd {
		return false, ""
	}
	var placement, format string
	flags := startupFlags(resolved.cmd, "foreground-startup", func(flags *pflag.FlagSet) {
		startupUsageFlags(resolved.cmd)(flags)
		flags.StringVar(&placement, "placement", "pool", "")
		flags.StringVar(&format, "output-format", "text", "")
	})
	err := flags.Parse(resolved.remaining)
	return err != nil || placement != "pool", format
}

// Keep only the existing static compatibility route when no enabled plugin
// contributes its parent. This shell implements no entity policy or CRUD.
func ensureDispatchCompatibilityCommand() {
	for _, parent := range rootCmd.Commands() {
		if parent.Name() == "tasks" {
			for _, child := range parent.Commands() {
				if child == tasksDispatchCmd {
					return
				}
			}
			parent.AddCommand(tasksDispatchCmd)
			return
		}
	}
	parent := &cobra.Command{Use: "tasks", Short: "Dispatch and provider-contributed commands"}
	parent.AddCommand(tasksDispatchCmd)
	rootCmd.AddCommand(parent)
}
