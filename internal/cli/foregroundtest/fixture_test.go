//go:build darwin || linux

package foregroundtest

import (
	"bytes"
	"testing"

	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/cli/internal/testaccess"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

// Keep these tests serial. Cobra flags, the invoker, HOME and the runtime
// environment are process-wide. Only the package boundary isolates them.
var tasksDispatchCmd = cli.RegisteredDispatchForTest(testaccess.New())

type cliFixtureEngine = clifixture.Engine

func singleShotCommandFixture(t *testing.T) *bytes.Buffer {
	t.Helper()
	return clifixture.PrepareCommand(t, tasksDispatchCmd)
}

func cliWorkflowFixture(t *testing.T) (string, *cliFixtureEngine, *clifixture.Gate, *dispatch.AdhocDeps, mcp.DaemonToolDeps) {
	t.Helper()
	singleShotCommandFixture(t)
	engine, gates := &cliFixtureEngine{}, &clifixture.Gate{}
	root, a, deps := clifixture.SetupWorkflow(t, engine, gates)
	return root, engine, gates, a, deps
}

func installCLIFixtureTool(t *testing.T, deps mcp.DaemonToolDeps) {
	t.Helper()
	cli.DispatchForTest(testaccess.New(), t.Cleanup, deps, true)
}

func setDispatchParityCLI(t *testing.T, tool *mcp.DaemonTool) {
	t.Helper()
	cli.BindDispatchForTest(testaccess.New(), t.Cleanup, tool)
}
