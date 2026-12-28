//go:build darwin || linux

package adhocorch

import (
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the installed daemon capability and the bundled workflow together.
func TestAdhocFixRoundStockWorkflow(t *testing.T) {
	f := newAOFixture(t, aoOptions{stock: true, processName: aoStockProcess, title: "ao retained fix fixture"})
	first := f.dispatch(t)
	aoAssertTerminal(t, first, "completed")
	if t.Failed() {
		return
	}
	original := aoResultLine(t, first.out)
	path := filepath.Join(f.home, "review.txt")
	const feedback = "Append the missing reviewer correction"
	aoWrite(t, path, feedback, 0600)
	fix := f.dispatch(t, "--fix-base", original.get("ref"), "--fix-feedback-file", path)
	aoAssertTerminal(t, fix, "completed")
	result := aoResultLine(t, fix.out)
	if result.get("base") != original.get("head") || result.get("head") == result.get("base") || result.get("ref") == original.get("ref") {
		t.Fatalf("expected a successor delivery: %s then %s", original.raw, result.raw)
	}
	if got := aoGitOK(t, f.root, "rev-parse", original.get("ref")); got != original.get("head") {
		t.Fatal("original delivery changed", got)
	}
	if got := aoGitOK(t, f.remote, "for-each-ref"); got != "" {
		t.Fatal("unexpected remote refs", got)
	}
	calls := f.witnesses(t)
	if len(calls) != 2 || aoArgvContains(calls[1].Argv, "resume") || !strings.Contains(calls[1].Prompt, feedback) || aoStateIndex(t, fix.out, "needs_design") >= 0 {
		t.Fatalf("expected a fresh implementation invocation with feedback, saw %d calls", len(calls))
	}
}
