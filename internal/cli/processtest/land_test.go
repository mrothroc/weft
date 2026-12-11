//go:build darwin || linux

package processtest

import (
	"strings"
	"testing"
)

func TestLandCLIRefusesStaticTaskReview(t *testing.T) {
	f := newLandFixture(t, "static")
	report := f.run(3, "refused", "missing-review-verdict")
	if report.BlockingItem != "alpha" || len(report.Items) != 1 || report.Items[0].Key != "alpha" ||
		report.Items[0].Reason != "missing-review-verdict" || report.Failure == nil ||
		!strings.Contains(report.Failure.NextStep, "record a complete independent task code review") || f.targetOID() != f.initial {
		t.Fatalf("static review must name the refused item and next step without advancing the target: %+v", report)
	}
	f.assertClean()
}

func TestLandCLIEmptyQueue(t *testing.T) {
	f := newLandFixture(t, "empty")
	report := f.run(6, "empty", "empty-queue")
	if len(report.Items) != 0 || f.targetOID() != f.initial {
		t.Fatalf("empty queue landed work: %+v", report)
	}
	f.assertClean()
}

func TestLandCLIRegistrationAndHelp(t *testing.T) {
	f := newLandFixture(t, "empty")
	root := f.cli("--help")
	if root.ExitCode != 0 || !strings.Contains(root.Stdout, "\n  land ") {
		t.Fatalf("root help must list land: %s %s", root.Stdout, root.Stderr)
	}
	help := f.cli("land", "--help")
	for _, token := range []string{"--root", "--queue", "resume"} {
		if help.ExitCode != 0 || !strings.Contains(help.Stdout, token) {
			t.Fatalf("land help must list %s: %s %s", token, help.Stdout, help.Stderr)
		}
		code := f.cli("code", "review", "--help")
		for _, token := range []string{"--task-id", "--base-ref"} {
			if code.ExitCode != 0 || !strings.Contains(code.Stdout, token) {
				t.Fatalf("code review help must list %s: %s %s", token, code.Stdout, code.Stderr)
			}
		}
	}

}

func TestLandCLIRefusesManualItemWithoutEngineEvidence(t *testing.T) {
	f := newLandFixture(t, "manual")
	report := f.run(3, "refused", "missing-engine-evidence")
	if len(report.Items) != 1 || report.Items[0].Key != "alpha" || report.Items[0].Reason != "missing-engine-evidence" ||
		report.Failure == nil || !strings.Contains(report.Failure.NextStep, "confirmed terminal finalizer record") || f.targetOID() != f.initial {
		t.Fatalf("manual result must name the missing evidence and the next step without advancing the target: %+v", report)
	}
	f.assertClean()
}
