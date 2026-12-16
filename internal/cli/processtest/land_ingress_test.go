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
	"wefthq.dev/weft/internal/landqueue"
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

// A task-scoped attestation supplied through the ingress path lands exactly as
// the same review does through a hand-written queue manifest. The importer pins
// the attested task review as the item's owner input so weft-local selects its
// attested admission path rather than the legacy static-only path.
func TestLandFromIngressLandsAttestedTaskReview(t *testing.T) {
	f := newLandFixture(t, "attested")
	item := f.items[0]
	run := item.Run
	db := filepath.Join(f.root, storepaths.DirName, storepaths.DaemonDBFileName)
	proof, err := adhoclease.ReadLandResult(t.Context(), db, f.root, run.ID, run.Attempt)
	if err != nil {
		t.Fatal(err)
	}
	hash := func(v string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(v))) }
	candidate := ingress.Candidate{
		Project: f.root, SourceRoot: f.root, Source: item.Source, RunID: run.ID, Attempt: run.Attempt,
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
	var pending ingress.Item
	if result.ExitCode != 0 || json.Unmarshal([]byte(result.Stdout), &pending) != nil || pending.ReceiptRef != proof.OperationID {
		t.Fatalf("enqueue: %s %s", result.Stdout, result.Stderr)
	}

	// Record the static code review and attest it independently, exactly as the
	// test's hand-written queue manifest fixture does.
	f.attestResult(&f.items[0])
	if f.items[0].ReviewRef == "" || len(f.items[0].OwnerInput) == 0 {
		t.Fatal("fixture did not record and pin the attested review")
	}

	result = f.cli("land", "--root", f.root, "--from-ingress", pending.Key, "--review-ref", f.items[0].ReviewRef,
		"--repository", f.target, "--target-ref", landRef, "--git-provider", "weft-local", "--verification-provider", "weft-local")
	var report landqueue.Report
	if result.ExitCode != 0 || json.Unmarshal([]byte(result.Stdout), &report) != nil ||
		report.Outcome != landqueue.AllLanded || report.Exit != 0 || len(report.Items) != 1 {
		t.Fatalf("ingress land: exit %d, %s %s", result.ExitCode, result.Stdout, result.Stderr)
	}
	landed := report.Items[0]
	task := f.deliveries[item.Key]
	if landed.Key != pending.Key || landed.State != "landed" || !landed.Released || landed.Settlement == nil ||
		landed.Settlement.Disposition != "applied" || landed.Settlement.Task != task {
		t.Fatalf("unsettled %s: %+v", item.Key, landed)
	}
	tree := cliFixtureGit(t, f.target, "rev-parse", landed.AppliedCommit+"^{tree}")
	if tree == "" || tree != landed.VerifiedTree || tree != landed.ObservedTree {
		t.Fatalf("tree mismatch: target=%s verified=%s observed=%s", tree, landed.VerifiedTree, landed.ObservedTree)
	}
	if f.targetOID() != landed.AppliedCommit {
		t.Fatal("target tip differs from the landed result")
	}
	f.assertClean()
}
