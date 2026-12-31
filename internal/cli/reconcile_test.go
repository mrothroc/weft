package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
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
func reconcileReportWithDiagnostic(diagnostic string) *reconcile.Report {
	return &reconcile.Report{
		Version:     1,
		Request:     reconcile.Request{Entity: entity.Ref{Kind: "release", ID: "r1"}, Target: "ready"},
		ProcessName: "flow",
		Current:     "cold",
		Status:      "ok",
		Items: []reconcile.Item{{
			Source:     "gate",
			Gate:       "ship",
			Kind:       "violation",
			Diagnostic: diagnostic,
		}},
	}
}

func TestReconcileTextOutputQuotesUnescaped(t *testing.T) {
	r := reconcileReportWithDiagnostic(`task "Write greeting"`)
	var buf bytes.Buffer
	if err := writeReconcileText(&buf, r); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, `\"`) {
		t.Fatalf("text output escaped quotes: %s", out)
	}
	if !strings.Contains(out, `task "Write greeting"`) {
		t.Fatalf("text output missing unescaped diagnostic: %s", out)
	}
}

func TestReconcileTextOutputControlCharsSafe(t *testing.T) {
	r := reconcileReportWithDiagnostic("line1\nline2\t\x1b[31mred")
	var buf bytes.Buffer
	if err := writeReconcileText(&buf, r); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, "line1\nline2") || strings.ContainsRune(out, '\t') || strings.ContainsRune(out, '\x1b') {
		t.Fatalf("text output contains raw control characters: %q", out)
	}
	if !strings.Contains(out, `line1\nline2\t\x1b[31mred`) {
		t.Fatalf("text output did not escape control characters: %q", out)
	}
}

func TestReconcileJSONOutputQuoteUnchanged(t *testing.T) {
	r := reconcileReportWithDiagnostic(`task "Write greeting"`)
	var buf bytes.Buffer
	cmd := &cobra.Command{}
	cmd.Flags().Bool("json", true, "")
	cmd.SetOut(&buf)
	if err := renderReconciliation(cmd, &reconciliation.Result{Report: r}, nil); err != nil {
		t.Fatal(err)
	}
	want := `{"version":1,"entity":{"kind":"release","id":"r1"},"target":"ready","process_name":"flow","current":"cold","status":"ok","items":[{"source":"gate","gate":"ship","binding_index":0,"kind":"violation","diagnostic":"task \"Write greeting\""}]}` + "\n"
	if got := buf.String(); got != want {
		t.Fatalf("JSON output changed:\n got: %s\nwant: %s", got, want)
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
