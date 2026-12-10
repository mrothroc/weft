//go:build darwin || linux

package processtest

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLandCLIThreeResultsInOrder(t *testing.T) {
	f := newLandFixture(t, "")
	report := f.run(0, "all-landed", "")
	if len(report.Items) != 3 {
		t.Fatalf("want three landed items: %+v", report)
	}
	parent := f.initial
	for i, item := range report.Items {
		if item.Key != f.items[i].Key || item.State != "landed" || item.AppliedCommit == "" {
			t.Fatalf("unexpected item %d: %+v", i, item)
		}
		if got := cliFixtureGit(t, f.target, "rev-parse", item.AppliedCommit+"^"); got != parent {
			t.Fatalf("parent of %s = %s, want %s", item.Key, got, parent)
		}
		tree := cliFixtureGit(t, f.target, "rev-parse", item.AppliedCommit+"^{tree}")
		if item.VerifiedTree != tree || item.ObservedTree != tree {
			t.Fatalf("wrong tree for %s: %+v, want %s", item.Key, item, tree)
		}
		if got := cliFixtureGit(t, f.target, "show", item.AppliedCommit+":"+item.Key); got != item.Key {
			t.Fatalf("missing result %s", item.Key)
		}
		parent = item.AppliedCommit
	}
	if f.targetOID() != parent {
		t.Fatal("target does not end at final applied commit")
	}
	f.assertClean()
}

func TestLandCLITargetMoved(t *testing.T) {
	f := newLandFixture(t, "move")
	report := f.run(3, "refused", "target-moved")
	if len(report.Items) != 3 || report.Items[0].Key != "alpha" || report.Items[0].Reason != "target-moved" ||
		report.Items[1].State != "unattempted" || report.Items[2].State != "unattempted" ||
		f.targetOID() != f.competing {
		t.Fatalf("target race did not stop at first item: %+v", report)
	}
	f.assertClean()
}

func TestLandCLIVerificationRedOnRebasedTree(t *testing.T) {
	f := newLandFixture(t, "red")
	f.git("checkout", "-q", "result-alpha")
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "./check.sh")
	cmd.Dir = f.root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("original branch must pass: %v %s", err, out)
	}
	f.git("checkout", "-q", "operator")
	report := f.run(3, "refused", "verification-red")
	if len(report.Items) != 3 || report.Items[0].Key != "alpha" || report.Items[0].Reason != "verification-red" ||
		f.targetOID() != f.initial {
		t.Fatalf("expected named refusal on rebased tree: %+v", report)
	}
	f.assertClean()
}

func TestLandCLITreeMismatch(t *testing.T) {
	f := newLandFixture(t, "mismatch")
	report := f.run(4, "stopped", "tree-mismatch")
	if len(report.Items) != 3 || report.Items[0].AppliedCommit != f.targetOID() || f.targetOID() == f.initial ||
		report.Items[1].State != "unattempted" || report.Items[0].VerifiedTree == report.Items[0].ObservedTree {
		t.Fatalf("mismatch must retain the acknowledgment and stop: %+v", report)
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

func TestLandCLIConflictSecondOfThree(t *testing.T) {
	f := newLandFixture(t, "conflict")
	report := f.run(3, "refused", "rebase-conflict")
	if len(report.Items) != 3 || report.Items[0].State != "landed" || report.Items[0].AppliedCommit != f.targetOID() ||
		report.Items[1].Key != "beta" || report.Items[1].Reason != "rebase-conflict" || report.Items[2].State != "unattempted" {
		t.Fatalf("conflict must preserve just the first landing: %+v", report)
	}
	f.assertClean()
}

func TestLandCLIRegistrationAndHelp(t *testing.T) {
	f := newLandFixture(t, "")
	root := f.cli("--help")
	if root.ExitCode != 0 || !strings.Contains(root.Stdout, "\n  land ") {
		t.Fatalf("root help must list land: %s %s", root.Stdout, root.Stderr)
	}
	help := f.cli("land", "--help")
	for _, token := range []string{"--root", "--queue", "resume"} {
		if help.ExitCode != 0 || !strings.Contains(help.Stdout, token) {
			t.Fatalf("land help must list %s: %s %s", token, help.Stdout, help.Stderr)
		}
	}
	if filepath.Dir(f.root) != f.dir {
		t.Fatal("fixture must run outside the explicit root")
	}
	f.run(0, "all-landed", "")
	f.assertClean()
}
