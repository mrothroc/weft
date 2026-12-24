//go:build unix

package pluginserver

import (
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestEnvironmentProblemCoordinatedPool(t *testing.T) {
	f := newCorePoolFixture(t)
	d, w, lease, bound := enterPoolTerminal(f)
	reason := executor.EnvironmentProblem{Kind: "tool_failure", Detail: "export failed"}.FailureReason()
	err := w.FailWithDrain(bound, lease.LeaseToken, reason, executor.DrainEvidence{State: "proven_drained", Reason: executor.DrainReasonNoEngineLaunch})
	poolFixtureOK(t, "settle coordinated failure", err)
	scope := f.trust.scope
	req := daemonproto.EnvironmentProblemsParams{Version: 1, Mode: "inspect", Root: scope.ProjectRoot, ProviderNamespace: scope.ProviderNamespace, RunID: d.RunID}
	raw, err := f.control.HandleRequest(t.Context(), "read", "daemon", daemonproto.MethodEnvironmentProblems, redispatchRaceJSON(t, req))
	poolFixtureOK(t, "inspect coordinated failure", err)
	out, err := daemonproto.DecodeEnvironmentProblemsResult(raw, req)
	poolFixtureOK(t, "decode coordinated failure", err)
	if len(out.Items) != 1 || out.Items[0].Source != "coordinated" || out.Items[0].TaskID != d.TaskID || !out.Items[0].Pending {
		t.Fatalf("unexpected coordinated report: %+v", out.Items)
	}
}
