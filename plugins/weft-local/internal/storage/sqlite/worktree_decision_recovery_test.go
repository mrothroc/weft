package sqlite

import (
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestNativeWorktreeRecoveryRequiresOwnerTransaction(t *testing.T) {
	f := selectionFixture(t)
	root, err := executor.CanonicalWorktreePath(f.s.projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	record := executor.WorktreeRecord{TaskID: f.grant.TaskID, SourceRoot: root, RootDir: t.TempDir()}
	if err := f.s.WithTx(t.Context(), func(tx storage.Store) error {
		_, err := tx.(storage.WorktreeDecisionRecoveryReader).InspectWorktreeDecisionRecovery(t.Context(), record)
		if err == nil {
			t.Fatal("ordinary transaction enabled native recovery")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.DecisionContextStore().WithTx(t.Context(), func(tx storage.Store) error {
		out, err := tx.(storage.WorktreeDecisionRecoveryReader).InspectWorktreeDecisionRecovery(t.Context(), record)
		if err != nil {
			t.Fatal(err)
		}
		if out.InspectionReleased || out.RecoveryHeld {
			t.Fatal("missing inspection manufactured release", out)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
func TestNativeWorktreeRecoveryConsumptionVeto(t *testing.T) {
	f := selectionFixture(t)
	// This reader fixture supplies retained claim evidence only. It grants no
	// execution/effect authority; real reservation fencing is tested by its owner.
	if _, err := f.s.DB().Exec(`INSERT INTO decision_consumption_claims(preparation_id,decision_id,provider_namespace,repo_root,task_id,decision_revision,context_revision,task_revision,state) VALUES('preparation','decision',?,?,?,'revision','context','task-version','accepted')`, f.p.ExpectedProviderNamespace, f.s.projectRoot, f.grant.TaskID); err != nil {
		t.Fatal(err)
	}
	root, err := executor.CanonicalWorktreePath(f.s.projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	record := executor.WorktreeRecord{TaskID: f.grant.TaskID, SourceRoot: root, RootDir: t.TempDir()}
	if err := f.s.DecisionContextStore().WithTx(t.Context(), func(tx storage.Store) error {
		out, err := tx.(storage.WorktreeDecisionRecoveryReader).InspectWorktreeDecisionRecovery(t.Context(), record)
		if err != nil {
			return err
		}
		if !out.RecoveryHeld || out.Reason != "decision-consumption-hold" {
			t.Fatal("claim hold omitted", out)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
