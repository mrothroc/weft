//go:build darwin || linux

package enrolltest

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/cli/internal/testaccess"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

type cliFixtureEngine struct{ calls int }

func (e *cliFixtureEngine) Execute(ctx context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.calls++
	return clifixture.Commit(ctx, ws)
}

func cliWorkflowFixture(t *testing.T) (string, *cliFixtureEngine, *clifixture.Gate, *dispatch.AdhocDeps, mcp.DaemonToolDeps) {
	t.Helper()
	clifixture.PrepareCommand(t, cli.RegisteredDispatchForTest(testaccess.New()))
	engine, gates := &cliFixtureEngine{}, &clifixture.Gate{}
	root, a, deps := clifixture.SetupWorkflow(t, engine, gates)
	return root, engine, gates, a, deps
}
