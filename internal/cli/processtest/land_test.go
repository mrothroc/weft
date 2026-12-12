//go:build darwin || linux

package processtest

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func TestLandCLIRefusesStorageWithoutSettlement(t *testing.T) {
	f := newLandFixture(t, "static")
	const name = "land-storage-fixture"
	binary := filepath.Join(f.dir, name)
	source := strings.Replace(precedenceFixtureSource, `case "request":`,
		"case \"request\":\n record(fmt.Sprintf(\"%s/%s\",m[\"component\"],m[\"method\"]))", 1)
	f.write("storage-fixture.go", source, 0600)
	build := cliartifact.OwnedGoCommand(t, t.Context(), "build", "-o", binary, filepath.Join(f.dir, "storage-fixture.go"))
	if out, err := cliartifact.RunSharedCompile(t.Context(), build); err != nil {
		t.Fatalf("build storage fixture: %v\n%s", err, out)
	}
	f.write("home/.weft/plugins/"+name+"/plugin.yaml", "name: "+name+"\nversion: 1.0.0\ntransport: stdio\nbinary: "+binary+
		"\ncomponents:\n  storage:\n    enabled: true\n", 0600)
	path := storepaths.ForProjectStore("", f.root).ProjectDB()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	report := f.run(3, "refused", "provider-unavailable")
	if report.Failure == nil || !strings.Contains(report.Failure.Detail, name) ||
		!strings.Contains(report.Failure.Detail, wire.LandSettlementCapability) ||
		!strings.Contains(report.Failure.NextStep, wire.LandSettlementCapability) || f.targetOID() != f.initial {
		t.Fatalf("storage capability refusal did not name the owner or left effects: %+v", report)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("bundled gates store changed after refusal: %v", err)
	}
	calls, err := os.ReadFile(binary + ".calls")
	if err != nil || strings.Contains(string(calls), "storage/"+wire.MethodLandAdmit) ||
		strings.Contains(string(calls), "storage/"+wire.MethodLandSettle) {
		t.Fatalf("storage calls = %q, error = %v", calls, err)
	}
	f.assertClean()
}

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
