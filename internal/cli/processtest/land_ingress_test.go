//go:build darwin || linux

package processtest

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/landqueue/ingress"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// The provider, attachment, terminal receipt and static review are real.
// Supply only the dispatch projection omitted by this lower-level fixture.
func TestLandIngressOwnerRejectsFabricatedReview(t *testing.T) {
	f := newLandFixture(t, "static")
	delivery := f.items[0]
	run := delivery.Run
	db := filepath.Join(f.root, storepaths.DirName, storepaths.DaemonDBFileName)
	proof, err := adhoclease.ReadLandResult(t.Context(), db, f.root, run.ID, run.Attempt)
	if err != nil {
		t.Fatal(err)
	}
	hash := func(v string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(v))) }
	candidate := ingress.Candidate{
		Project: f.root, SourceRoot: f.root, Source: delivery.Source, RunID: run.ID, Attempt: run.Attempt,
		TaskID: proof.OwnerScope.TaskRef, Owner: proof.OwnerScope.Audience, StoreID: proof.OwnerScope.StoreID, Actor: proof.Actor,
		Executor: "fixture", Kind: executor.TerminalReportComplete, Validation: "validated",
		EventID: "fixture-terminal", Sequence: 1, Digest: hash("terminal"),
	}
	view := map[string]any{"outcome": "completed", "exit_code": 0, "provider_terminal": "confirmed", "report_kind": "complete"}
	raw := f.evidenceJSON(map[string]any{
		"version": 1, "store_root": f.root, "source_root": f.root, "run_id": run.ID, "attempt": run.Attempt,
		"state": "terminal", "selection": view, "candidate": candidate, "terminal": view,
	})
	inputs := runtimepath.Inputs{Home: f.home, TempDir: f.dir}
	layout, err := inputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	outcomes := filepath.Join(layout.Root, "run-outcomes", hash(f.root))
	if err := runtimepath.EnsurePrivateDirectory(outcomes); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outcomes, hash(run.ID)+".json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	result := f.cli("land", "enqueue", "--root", f.root, "--run-id", run.ID, "--attempt", "1")
	var item ingress.Item
	if result.ExitCode != 0 || json.Unmarshal([]byte(result.Stdout), &item) != nil || item.ReceiptRef != proof.OperationID {
		t.Fatalf("enqueue: %s %s", result.Stdout, result.Stderr)
	}
	for _, review := range []string{"fabricated", delivery.ReviewRef} {
		result = f.cli("land", "--root", f.root, "--from-ingress", item.Key, "--review-ref", review,
			"--repository", f.target, "--target-ref", landRef, "--git-provider", "weft-local", "--verification-provider", "weft-local")
		var report landFixtureReport
		if result.ExitCode != 3 || json.Unmarshal([]byte(result.Stdout), &report) != nil || report.BlockingItem != item.Key ||
			report.Reason != "missing-review-verdict" || report.Failure == nil ||
			!strings.Contains(report.Failure.NextStep, "record a complete independent task code review") || f.targetOID() != f.initial {
			t.Fatalf("owner refusal: %s %s", result.Stdout, result.Stderr)
		}
		if _, err := os.Stat(filepath.Join(layout.Landing(), report.QueueID+".json")); !os.IsNotExist(err) {
			t.Fatal("pre-admission journal", err)
		}
	}
	f.assertClean()
}
