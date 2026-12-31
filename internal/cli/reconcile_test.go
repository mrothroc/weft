package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/internal/daemon/reconciliation"
)

func actionOutput(t *testing.T, rows []reconciliation.Outcome, asJSON bool) (string, int) {
	t.Helper()
	var buf bytes.Buffer
	cmd := &cobra.Command{}
	cmd.Flags().Bool("json", asJSON, "")
	cmd.SetOut(&buf)
	r := &reconcile.Report{Version: 1, Items: []reconcile.Item{{Source: "gate", Gate: "ship", Kind: "violation", Description: "original gate finding"}}}
	err := renderReconciliation(cmd, &reconciliation.Result{Report: r, Actions: &rows}, nil)
	if asJSON && !json.Valid(buf.Bytes()) {
		t.Fatalf("expected a single JSON object: %s", buf.String())
	}
	if err == nil {
		return buf.String(), 0
	}
	var exit *reconcileExit
	if !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return buf.String(), exit.ExitCode()
}

func TestReconcileReleaseApplyTextAndJSON(t *testing.T) {
	rows := []reconciliation.Outcome{
		{Subject: &entity.Ref{Kind: "task", ID: "readyA"}, Status: reconcile.Performed, Reason: "dispatched", RunID: "runA", AdmissionKey: "keyA"},
		{Subject: &entity.Ref{Kind: "task", ID: "blockedB"}, Status: reconcile.Skipped, Reason: "incomplete_blocker"},
		{Subject: &entity.Ref{Kind: "task", ID: "errorC"}, Status: reconcile.Failed, Reason: "refused", Diagnostic: "distinct placement diagnostic"},
	}
	for _, asJSON := range []bool{false, true} {
		out, code := actionOutput(t, rows, asJSON)
		if code != 1 {
			t.Fatal(code)
		}
		for _, want := range []string{"original gate finding", "readyA", "dispatched", "keyA", "runA", "blockedB", "skipped", "incomplete_blocker", "errorC", "failed", "distinct placement diagnostic"} {
			if !bytes.Contains([]byte(out), []byte(want)) {
				t.Fatalf("missing %s in %s", want, out)
			}
		}
	}
}
func TestReconcileReleaseApplyExitCodes(t *testing.T) {
	ok := reconciliation.Outcome{Status: reconcile.Performed}
	skip := reconciliation.Outcome{Status: reconcile.Skipped}
	fail := reconciliation.Outcome{Status: reconcile.Failed}
	for _, tc := range []struct {
		want int
		rows []reconciliation.Outcome
	}{
		{0, []reconciliation.Outcome{}}, {0, []reconciliation.Outcome{ok, ok}}, {2, []reconciliation.Outcome{ok, skip}}, {2, []reconciliation.Outcome{skip}}, {1, []reconciliation.Outcome{fail}}, {1, []reconciliation.Outcome{skip, fail, ok}},
	} {
		if _, got := actionOutput(t, tc.rows, true); got != tc.want {
			t.Fatalf("%v: exit %d want %d", tc.rows, got, tc.want)
		}
	}
}
