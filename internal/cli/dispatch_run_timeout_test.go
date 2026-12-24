package cli

import (
	"bytes"
	"strings"
	"testing"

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
