//go:build darwin || linux

package singleshot

import (
	"strings"
	"testing"
)

// TestSingleShotNoChangeEvidence proves AC6: an investigation-style task whose
// engine changes nothing but emits a valid structured no-change payload
// completes, and the payload's own reason and checks survive into the run
// stdout finding.
func TestSingleShotNoChangeEvidence(t *testing.T) {
	f := newSingleShotFixture(t, "no-change")
	beforeHead := singleShotGit(t, f.root, "rev-parse", "HEAD")
	out, stderr, code := f.observedDispatch(t, "legitimate-no-change")
	if code != 0 {
		t.Fatalf("no-change dispatch exit=%d:\nstdout:\n%s\nstderr:\n%s", code, out, stderr)
	}
	assertTerminal(t, out, "completed", 0)
	if got := f.taskStatus(t); got != "delivered" {
		t.Fatalf("task status=%q want delivered", got)
	}
	// Nothing changed: the delivered result names the same commit as its base.
	validated := findLines(parseWire(out), "result", "validated")
	if len(validated) != 1 {
		t.Fatalf("expected one validated result line:\n%s", out)
	}
	if base, head := validated[0].get("base"), validated[0].get("head"); base == "" || base != head {
		t.Fatalf("valid no-change run did not pin base==head: base=%q head=%q", base, head)
	}
	if got := singleShotGit(t, f.root, "rev-parse", "HEAD"); got != beforeHead {
		t.Errorf("no-change run changed the source checkout: %s -> %s", beforeHead, got)
	}
	f.assertProvisionedWorkspace(t, f.engineRoots(t))
	f.assertSourceUntouched(t)

	// Assert only the product's stdout finding, never the engine's stderr tee.
	findings := findLines(parseWire(out), "type", "no_change_declared")
	var message string
	for _, finding := range findings {
		if strings.HasPrefix(finding.raw, "finding ") {
			message = finding.get("message")
			break
		}
	}
	for _, want := range []string{
		"Investigation found result.txt already correct.",
		"Inspect result.txt: The committed content already records the fixture result.",
	} {
		if !strings.Contains(message, want) {
			t.Errorf("stdout no_change_declared finding did not surface %q:\n%s", want, out)
		}
	}
	// Both gates still observed the run: the no-change declaration is evidence,
	// not a skipped transition.
	assertGateEvaluated(t, out, "acceptance_check", "working->gate_check")
	assertGateEvaluated(t, out, "verification", "gate_check->delivered")
}
