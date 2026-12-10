package service

import (
	"context"
	"errors"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestInRunAttestationPublicLockUnchanged(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	svc, store, task, _, command := attestationFixture(t, model.TaskStatusClaimed)
	var err error
	task, err = svc.tasks.TransitionTask(t.Context(), task.ID, TaskTransitionCommand{Status: model.TaskStatusDesignReady, Force: true, SkipAudit: true})
	if err != nil {
		t.Fatal(err)
	}
	if task.ClaimedBy != "claimant" {
		t.Fatal("fixture lost claimant", task.ClaimedBy)
	}
	holder := "claimant"
	if _, err := store.UpdateTask(t.Context(), task.ID, model.UpdateTaskData{LockedBy: &holder, ExpectedUpdatedAt: &task.UpdatedAt}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Attest(t.Context(), command); err == nil {
		t.Fatal("public locked-task attestation accepted")
	}
	for _, actor := range []string{"author", "claimant"} {
		t.Run(actor, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			command.ReviewerID = actor
			err := store.WithTx(context.Background(), func(tx storage.Store) error {
				_, e := svc.attestInTransaction(t.Context(), tx, command, &inRunAttestationProof{actor: actor, parent: holder, task: task.ID})
				return e
			})
			rule := "reviewer_not_design_author"
			if actor == "claimant" {
				rule = "reviewer_not_task_claimant"
			}
			requireAttestationRule(t, err, rule)
		})
	}
}

func TestArtifactVerdictContract(t *testing.T) {
	for _, payload := range []string{`{}`, `{"version":1,"version":1}`, `null`, `{"reviewer_id":"author"}`, `{"version":1,"stored_ref":null}`} {
		t.Run(payload, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			svc, store, task, design, c := attestationFixture(t, model.TaskStatusDesignReady)
			h := ArtifactHookService{Store: store, Tasks: svc.tasks, proof: &inRunAttestationProof{actor: "reviewer", parent: "claimant", task: task.ID}}
			input := executor.ArtifactInput{Binding: executor.ArtifactBinding{Actor: design.Author}, StoredRef: design.ID, Revision: designArtifactRevision(design), Receipt: c.StructuralReviewID}
			r := executor.ArtifactRequest{Phase: "publish", Hook: process.ArtifactHook{Handler: "design.attest"}, Binding: executor.ArtifactBinding{Actor: "reviewer", TaskRef: task.ID}, ExpectedRevision: input.Revision, Inputs: []executor.ArtifactInput{input}, Files: []executor.ArtifactFile{{Name: "design_verdict", Content: []byte(payload)}}}
			_, err := h.Invoke(t.Context(), r, "reviewer")
			var failure *executor.ArtifactError
			if !errors.As(err, &failure) || failure.Reason != "ARTIFACT_VERDICT_INVALID" {
				t.Fatalf("invalid verdict accepted/misclassified: %v", err)
			}
			if _, err = store.GetLatestDesignAttestation(t.Context(), design.ID); !errors.Is(err, model.ErrNotFound) {
				t.Fatalf("invalid verdict wrote attestation: %v", err)
			}
		})
	}
}
