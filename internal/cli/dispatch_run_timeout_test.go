package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func dispatchRunTimeoutFixture() dispatch.DispatchOutcome {
	return dispatch.DispatchOutcome{
		Placement: "adhoc",
		RunID:     "run-timeout",
		Observation: &worker.RunObservation{
			Terminal: executor.TerminalReceipt{Kind: executor.TerminalReportComplete, Attempted: true, Confirmed: true},
		},
		Result: &dispatch.ResultReference{
			Kind: "git_branch", RepositoryLocator: "repo", RefName: "refs/heads/result", BaseCommit: "base", HeadCommit: "head",
		},
		RunTimeout: &dispatch.AdhocRunTimeout{
			Effective: "1h18m0s", Source: "derived_from_gate", Gate: "verification", Required: "1h17m0s", Margin: "1m0s",
		},
	}
}

func TestDispatchRunTimeoutIsReportedInTextAndJSON(t *testing.T) {
	result := dispatchRunTimeoutFixture()
	for _, format := range []string{"text", "json"} {
		var out bytes.Buffer
		if err := renderDispatchAs(format, &out, result, nil); err != nil {
			t.Fatalf("%s render: %v", format, err)
		}
		for _, want := range []string{"1h18m0s", "verification"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%s output lacks %q: %s", format, want, out.String())
			}
		}
	}
}

func TestDispatchGateBudgetRendering(t *testing.T) {
	out := dispatchRunTimeoutFixture()
	out.Placement = "adhoc"
	out.RunTimeout = nil
	out.Observation.Terminal.Kind = executor.TerminalReportFail
	err := errors.Join(&executor.HandledRunError{Reason: executor.GateRunBudgetReason}, &executor.GateRunBudgetError{
		Gate: "verification", Effective: 90 * time.Minute, Required: 77 * time.Minute, Remaining: 62*time.Minute + 23*time.Second,
	})
	for _, format := range []string{"text", "json"} {
		var buf bytes.Buffer
		var exit *DispatchExitError
		if e := renderDispatchAs(format, &buf, out, err); !errors.As(e, &exit) || exit.Code != 5 || exit.Outcome != "failed" {
			t.Fatal(e)
		}
		for _, want := range []string{"adhoc_dispatch_gate_budget_exhausted", "GATE_RUN_BUDGET_EXHAUSTED", "run budget ran out", "verification", "1h17m0s", "1h2m23s", "--timeout 1h45m0s"} {
			if !strings.Contains(buf.String(), want) {
				t.Errorf("%s missing %q: %s", format, want, buf.String())
			}
		}
		if strings.Contains(buf.String(), "tasks update") {
			t.Error("taskless outcome recommends status change")
		}
		if format == "json" {
			var got struct {
				Outcome string
				Code    int `json:"exit_code"`
				dispatch.AdhocDiagnostic
			}
			if e := json.Unmarshal(buf.Bytes(), &got); e != nil || got.Outcome != "failed" || got.Code != 5 || got.ReasonCode != executor.GateRunBudgetReason || got.Details["recommended_timeout"] != "1h45m0s" {
				t.Fatalf("json=%s err=%v", buf.String(), e)
			}
		}
	}
	for _, other := range []error{&executor.GateEvaluationRecoveryError{Err: err}, errors.New(err.Error()), errors.Join(err, errors.New("cleanup"))} {
		if dispatch.DiagnoseAdhoc(out, other).ReasonCode == executor.GateRunBudgetReason {
			t.Fatal("misclassified", other)
		}
	}
}
