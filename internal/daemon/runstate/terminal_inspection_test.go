package runstate

import (
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
)

// TestInspectTerminalReportsPreparedReasonWithoutEngineDiagnostic pins the
// run-state fallback: a prepared terminal whose reason is not an engine exit
// still reports its kind and reason.
func TestInspectTerminalReportsPreparedReasonWithoutEngineDiagnostic(t *testing.T) {
	const reason = "[claude:api_error] claude exited with code 1 (authentication_failed): Not logged in"
	store := New(filepath.Join(t.TempDir(), "daemon.db"))
	c := testContext()
	w := testWriter(t, store, c)
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	apply(t, w, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"})
	termination := executor.RunStateTermination{Kind: executor.TerminalReportFail, Reason: reason}
	apply(t, w, 2, executor.RunStateMutation{Kind: "prepare_terminal", Visit: 1, Termination: &termination})

	got, err := store.InspectTerminal(t.Context(), c.Run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Attempt != c.Run.Attempt || got.Kind != string(executor.TerminalReportFail) || got.Reason != reason || got.Diagnostic != nil {
		t.Fatalf("unexpected terminal inspection: %+v", got)
	}
}
