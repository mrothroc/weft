package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestEnvironmentProblemDisplay(t *testing.T) {
	if !strings.Contains(newTasksDispatchCommand().Long, "environment_problem") {
		t.Error("missing outcome in command help")
	}
	diagnostic := &executor.FailureDiagnostic{Reason: "ENVIRONMENT_PROBLEM/credential", Message: "registry refused"}
	for _, tc := range []struct {
		accepted   bool
		diagnostic *executor.FailureDiagnostic
		want       string
	}{
		{false, diagnostic, ""},
		{true, nil, ""},
		{true, &executor.FailureDiagnostic{Reason: "ENVIRONMENT_PROBLEM/other", Message: diagnostic.Message}, ""},
		{true, &executor.FailureDiagnostic{Reason: diagnostic.Reason, Message: "other"}, ""},
		{true, diagnostic, "environment_problem kind=\"credential\" detail=\"registry refused\"\n"},
	} {
		var buf bytes.Buffer
		p := executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: "ENVIRONMENT_PROBLEM/v1 credential registry refused", Diagnostic: tc.diagnostic}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := renderConfirmedEngineFailure(&buf, []executor.EventReceipt{{Accepted: tc.accepted, Event: &executor.RunEvent{Kind: "terminal_outcome", Payload: raw}}}); err != nil {
			t.Fatal(err)
		}
		if got := buf.String(); got != tc.want {
			t.Errorf("accepted=%t diagnostic=%+v report=%q want %q", tc.accepted, tc.diagnostic, got, tc.want)
		}
	}
}
