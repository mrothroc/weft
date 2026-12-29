package cli

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/cli/internal/testaccess"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// RegisteredDispatchForTest lets the serial workflow fixture save and reset
// the registered command before constructing its dependencies.
func RegisteredDispatchForTest(key testaccess.Key) *cobra.Command {
	key.Require()
	return tasksDispatchCmd
}

// DispatchForTest installs the fixture invoker only for the calling test.
// Enrollment exercises the registered command, dirty workspaces a fresh one.
func DispatchForTest(key testaccess.Key, cleanup func(func()), deps mcp.DaemonToolDeps, registered bool) *cobra.Command {
	key.Require()
	tool := mcp.NewDaemonToolWithDeps(nil, deps)
	bindDispatchFixture(cleanup, tool)
	if registered {
		return tasksDispatchCmd
	}
	return newTasksDispatchCommand()
}

// Use the real response types for recovery assertions.
type RecoveryEntryForTest = workspaceRecoveryEntry
type RecoveryHoldForTest = workspaceRecoveryHold

// RecoveryForTest preserves Find's full result, including a parent-only hit.
func RecoveryForTest(key testaccess.Key, name string) (*cobra.Command, []string, bool, error) {
	key.Require()
	switch name {
	case "recovery-list", "recovery-reclaim", "recovery-discard":
		cmd, rest, err := workspaceCmd.Find([]string{name})
		return cmd, rest, cmd == workspaceCmd, err
	default:
		return nil, nil, false, fmt.Errorf("unsupported recovery fixture command %q", name)
	}
}

func BindRecoveryForTest(key testaccess.Key) func() {
	key.Require()
	return newInvocation().bind(rootCmd)
}

// OpenRecoveryForTest supplies the same existing-only opener to the settled
// binding fixture without letting test support import the CLI.
func OpenRecoveryForTest(key testaccess.Key) func(context.Context, string, runtimepath.Layout, runtimepath.Inputs) (*adhoclease.EffectAttachment, error) {
	key.Require()
	return openWorkspaceRecoveryAttachment
}

// BindDispatchForTest supplies a pool tripwire or a foreground service to the
// registered command. The caller must keep the fixture serial until cleanup.
func BindDispatchForTest(key testaccess.Key, cleanup func(func()), tool dispatchInvoker) {
	key.Require()
	bindDispatchFixture(cleanup, tool)
}

func bindDispatchFixture(cleanup func(func()), tool dispatchInvoker) {
	previous := tasksDispatchInvokerFactory
	tasksDispatchInvokerFactory = func() (dispatchInvoker, error) { return tool, nil }
	cleanup(func() { tasksDispatchInvokerFactory = previous })
}

// NewDispatchForTest returns an unattached command for tests that must avoid
// Cobra delegating Execute to the root.
func NewDispatchForTest(key testaccess.Key) *cobra.Command {
	key.Require()
	return newTasksDispatchCommand()
}

func CommandExitCodeForTest(key testaccess.Key, err error) int {
	key.Require()
	return commandExitCode(err)
}

func ListRecoveryForTest(key testaccess.Key, cmd *cobra.Command, inputs runtimepath.ProcessInputs) error {
	key.Require()
	return runWorkspaceRecoveryList(cmd, nil, inputs)
}
