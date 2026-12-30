//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

const cliFixtureWorkflow = clifixture.Workflow

type cliFixtureEngine = clifixture.Engine
type cliFixtureGate = clifixture.Gate

func cliFixtureGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	return clifixture.Git(t, root, args...)
}

func cliWorkflowFixture(t *testing.T) (string, *cliFixtureEngine, *cliFixtureGate, *dispatch.AdhocDeps, mcp.DaemonToolDeps) {
	t.Helper()
	singleShotCommandFixture(t)
	engine, gates := &cliFixtureEngine{}, &cliFixtureGate{}
	root, a, deps := clifixture.SetupWorkflow(t, engine, gates)
	return root, engine, gates, a, deps
}

func installCLIFixtureTool(t *testing.T, deps mcp.DaemonToolDeps) {
	t.Helper()
	tool := mcp.NewDaemonToolWithDeps(nil, deps)
	previous := tasksDispatchInvokerFactory
	tasksDispatchInvokerFactory = func() (dispatchInvoker, error) { return tool, nil }
	t.Cleanup(func() { tasksDispatchInvokerFactory = previous })
}

func TestDisputeDiagnosticOutput(t *testing.T) {
	outcome := dispatchCompletedFixture()
	outcome.Result = nil
	outcome.Observation.Terminal.Kind = executor.TerminalReportEscalate
	event := &executor.RunEvent{
		Kind:    "gate_evaluation",
		Payload: json.RawMessage(`{"gate_name":"fixture_check","evaluation_id":"fixture-evaluation","outcome":"rejected","dispute_diagnostic":{"code":"DISPUTE_NOT_EVALUATED","message":"The provider did not evaluate the dispute"}}`),
	}
	outcome.Observation.Events = []executor.EventReceipt{{Accepted: true, Event: event}}
	const code = "DISPUTE_NOT_EVALUATED"
	workerText, err := dispatchEventText(dispatchDisplayEvent{event: *event, confirmed: true})
	if err != nil || !strings.Contains(workerText, code) || !strings.Contains(workerText, "outcome=rejected") {
		t.Errorf("worker text did not disclose unevaluated dispute and rejection: %s (%v)", workerText, err)
	}
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			var output bytes.Buffer
			err := renderDispatchAs(format, &output, outcome, &executor.HandledRunError{Reason: "GATE_REJECTED_ON_RESUME"})
			var coded interface{ ExitCode() int }
			if !errors.As(err, &coded) || coded.ExitCode() != 3 {
				t.Fatalf("dispute diagnostic changed the terminal outcome: %v", err)
			}
			if format == "text" {
				if !strings.Contains(output.String(), code) {
					t.Errorf("dispute diagnostic missing in foreground text: %s", output.String())
				}
				return
			}
			var result struct {
				Diagnostics []struct {
					Code string `json:"code"`
				} `json:"dispute_diagnostics"`
			}
			if json.Unmarshal(output.Bytes(), &result) != nil || len(result.Diagnostics) != 1 || result.Diagnostics[0].Code != code {
				t.Errorf("dispute diagnostic missing from foreground JSON: %s", output.String())
			}
		})
	}
}
