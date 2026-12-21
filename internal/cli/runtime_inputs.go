package cli

import (
	"context"
	"errors"
	"github.com/spf13/cobra"
	"reflect"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func commandContext() context.Context {
	if ctx := rootCmd.Context(); ctx != nil {
		return ctx
	}
	return context.Background()
}

type invocation struct{ inputs runtimepath.ProcessInputs }

// Static Cobra metadata has no invocation snapshot. Execute binds real handlers
// before dispatch; an unbound fixture cannot silently acquire another snapshot.
func unboundInvocation(cmd *cobra.Command, _ []string) error {
	return &InvocationInputsMissingError{Command: cmd.CommandPath()}
}

// InvocationInputsMissingError reports a handler executed outside the bound root
// tree, without composition-supplied invocation inputs. A directly executed
// subcommand refuses instead of capturing a fresh process snapshot.
type InvocationInputsMissingError struct{ Command string }

func (e *InvocationInputsMissingError) Error() string {
	if e.Command == "" {
		return "command invocation inputs were not supplied"
	}
	return "command invocation inputs were not supplied for " + e.Command
}

func newInvocation() invocation { return invocation{inputs: runtimepath.CaptureProcess()} }

// Bind only invocation-dependent handlers. The shared Cobra tree is serial;
// restore its callbacks so a subsequent invocation cannot inherit this value.
func (i invocation) bind(root *cobra.Command) func() {
	previousProject := activeProjectLocation
	project := locateProject(i.inputs)
	activeProjectLocation = &project
	restore := []func(){func() { activeProjectLocation = previousProject }}
	bind := func(cmd *cobra.Command, fn func(*cobra.Command, []string) error) {
		old := cmd.RunE
		// A prior invocation (or fixture) may already have installed a capability
		// gate. Bind its saved handler, preserving the live refusal. Ungating then
		// restores this invocation's handler, and cleanup releases its snapshot.
		if original, gated := gatedOriginalHandlers[cmd]; gated {
			old = original.runE
			original.runE = fn
			gatedOriginalHandlers[cmd] = original
		} else {
			cmd.RunE = fn
		}
		restore = append(restore, func() {
			if original, gated := gatedOriginalHandlers[cmd]; gated {
				original.runE = old
				gatedOriginalHandlers[cmd] = original
			} else {
				cmd.RunE = old
			}
		})
	}
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		switch {
		case cmd.Name() == "exec" && cmd.Parent() != nil && cmd.Parent().Name() == "auth":
			bind(cmd, newAuthExecCommand(func(ctx context.Context, req coreplugin.ExecutionCredentialRequest) (coreplugin.ExecutionCredentialResponse, error) {
				return issueExecutionCredential(ctx, req, i.inputs)
			}, i.inputs).RunE)
		case cmd.Name() == "reload" && cmd.Parent() != nil && cmd.Parent().Name() == "plugin":
			bind(cmd, func(c *cobra.Command, a []string) error { return runPluginReload(c, a, i.inputs) })
		case cmd == workerStartCmd:
			bind(cmd, func(c *cobra.Command, _ []string) error { return runWorkerStart(c, i.inputs) })
		case cmd == workerListCmd:
			bind(cmd, func(c *cobra.Command, _ []string) error {
				output := workerListJSONOutputs[c]
				if output == nil {
					return errors.New("worker list output format was not registered")
				}
				asJSON, err := output()
				if err != nil {
					return err
				}
				return runWorkerListRoster(c, asJSON, i.inputs.Paths)
			})
		case cmd == workerStopCmd:
			bind(cmd, func(c *cobra.Command, a []string) error {
				all, _ := c.Flags().GetBool("all")
				return runWorkerStop(c, a, all, i.inputs.Paths)
			})
		case cmd == workerLogsCmd:
			bind(cmd, func(c *cobra.Command, a []string) error {
				lines, _ := c.Flags().GetInt("lines")
				return runWorkerLogs(c, a[0], lines, i.inputs.Paths)
			})
		case cmd == workerFleetListCmd:
			bind(cmd, func(c *cobra.Command, _ []string) error { return runWorkerFleetList(c, i.inputs.Paths) })
		case cmd == workerFleetEnrollCmd:
			bind(cmd, func(c *cobra.Command, a []string) error { return runWorkerFleetEnroll(c, a, i.inputs.Paths) })
		case cmd == workerFleetRotateCmd:
			bind(cmd, func(c *cobra.Command, a []string) error { return runWorkerFleetRotate(c, a, i.inputs.Paths) })
		case cmd == workerFleetRevokeCmd:
			bind(cmd, func(c *cobra.Command, a []string) error { return runWorkerFleetRevoke(c, a, i.inputs.Paths) })
		case cmd == workerFleetReenrollCmd:
			bind(cmd, func(c *cobra.Command, a []string) error { return runWorkerFleetReenroll(c, a, i.inputs.Paths) })
		case cmd == schedulerStartCmd:
			bind(cmd, func(c *cobra.Command, a []string) error { return runSchedulerStart(c, a, i.inputs.Paths) })
		case cmd == landCmd || cmd == landResumeCmd || cmd == landAutoCmd || cmd == landInboxCmd || cmd == landEnqueueCmd:
			bind(cmd, func(c *cobra.Command, args []string) error { return runLand(c, args, i.inputs.Paths) })
		case cmd == landHoldCmd || cmd == landHoldSetCmd || cmd == landHoldStatusCmd || cmd == landHoldReleaseCmd:
			bind(cmd, func(c *cobra.Command, _ []string) error { return runLandHold(c, i.inputs.Paths) })
		case cmd == reconcileCmd:
			bind(cmd, func(c *cobra.Command, _ []string) error { return runReconcile(c, i.inputs.Paths) })
		case cmd == gateRunCmd:
			bind(cmd, func(c *cobra.Command, a []string) error { return runGate(c, a, i.inputs) })
		case cmd == tasksDispatchCmd:
			bind(cmd, func(c *cobra.Command, a []string) error { return runTasksDispatchCommand(c, a, i.inputs) })
		case cmd == runWaitCmd:
			bind(cmd, func(c *cobra.Command, a []string) error { return runWait(c, a, i.inputs) })
		case cmd == runInspectCmd:
			bind(cmd, func(c *cobra.Command, a []string) error { return runInspect(c, a, i.inputs) })
		case cmd == recoverBindingCmd:
			bind(cmd, func(c *cobra.Command, a []string) error { return runRecoverBinding(c, a, i.inputs) })
		case cmd == adhocEnrollCmd:
			bind(cmd, func(c *cobra.Command, a []string) error { return runAdhocEnroll(c, a, i.inputs.Paths) })
		case cmd == adhocEnableWALCmd:
			bind(cmd, func(c *cobra.Command, a []string) error { return runAdhocEnableWAL(c, a, i.inputs.Paths) })
		case cmd == issuerContextCmd:
			bind(cmd, func(c *cobra.Command, a []string) error { return runIssuerContext(c, a, i.inputs.Paths) })
		case cmd.Name() == "recovery-list" && cmd.Parent() != nil && cmd.Parent().Name() == "workspace":
			bind(cmd, func(c *cobra.Command, a []string) error {
				return runWorkspaceRecoveryList(c, a, i.inputs)
			})
		case cmd.Name() == "recovery-reclaim" && cmd.Parent() != nil && cmd.Parent().Name() == "workspace":
			bind(cmd, func(c *cobra.Command, a []string) error {
				return runWorkspaceRecoveryReclaim(c, a, i.inputs)
			})
		case cmd.Name() == "recovery-discard" && cmd.Parent() == workspaceCmd:
			bind(cmd, func(c *cobra.Command, a []string) error {
				return runWorkspaceRecoveryDiscard(c, a, i.inputs)
			})
		case cmd == workspaceResultBranchCmd:
			bind(cmd, func(c *cobra.Command, a []string) error { return runWorkspaceResultBranch(c, a, i.inputs) })
		}
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(root)
	oldPre := root.PersistentPreRunE
	if oldPre != nil && reflect.ValueOf(oldPre).Pointer() == reflect.ValueOf(unboundInvocation).Pointer() {
		root.PersistentPreRunE = func(c *cobra.Command, a []string) error { return initApp(c, a, i.inputs) }
		restore = append(restore, func() { root.PersistentPreRunE = oldPre })
	}
	if mcpCmd.Parent() != nil && mcpCmd.Root() == root {
		bind(mcpCmd, i.runMCP)
	}
	oldAuth := authSourceFactory
	if oldAuth != nil && reflect.ValueOf(oldAuth).Pointer() == reflect.ValueOf(defaultAuthSourceFactory).Pointer() {
		authSourceFactory = func(ctx context.Context) (authSource, error) { return initAuthApp(ctx, i.inputs) }
		restore = append(restore, func() { authSourceFactory = oldAuth })
	}
	return func() {
		for n := len(restore) - 1; n >= 0; n-- {
			restore[n]()
		}
	}
}
