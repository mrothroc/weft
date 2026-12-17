package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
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

func TestArtifactVerdictBlankSeverityIsRewritableRefusal(t *testing.T) {
	for _, verdict := range []string{model.DesignAttestationApproved, model.DesignAttestationNeedsRevision} {
		for _, raw := range []string{"", " \t\n "} {
			t.Run(verdict+"/"+raw, func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
				svc, store, task, design, c := attestationFixture(t, model.TaskStatusDesignReady)
				h := ArtifactHookService{Store: store, Tasks: svc.tasks, proof: &inRunAttestationProof{actor: "reviewer", parent: "claimant", task: task.ID}}
				input := executor.ArtifactInput{Binding: executor.ArtifactBinding{Actor: design.Author}, StoredRef: design.ID, Revision: designArtifactRevision(design), Receipt: c.StructuralReviewID}
				payload, err := json.Marshal(map[string]any{
					"version": 1, "stored_ref": design.ID, "revision": input.Revision, "structural_review_id": c.StructuralReviewID,
					"verdict": verdict, "findings": []map[string]string{{"message": "ok", "severity": "HIGH"}, {"message": "blank", "severity": raw}},
				})
				if err != nil {
					t.Fatal(err)
				}
				r := executor.ArtifactRequest{Phase: "publish", Hook: process.ArtifactHook{Handler: "design.attest"}, Binding: executor.ArtifactBinding{Actor: "reviewer", TaskRef: task.ID}, ExpectedRevision: input.Revision, Inputs: []executor.ArtifactInput{input}, Files: []executor.ArtifactFile{{Name: "design_verdict", Content: payload}}}
				before := b4ServiceGet(t, store, task.ID)
				_, err = h.Invoke(t.Context(), r, "reviewer")
				var failure *executor.ArtifactError
				if !errors.As(err, &failure) || failure.Reason != "ARTIFACT_VERDICT_INVALID" || !errors.Is(err, errInvalidFindingSeverity) {
					t.Fatalf("blank severity was not a rewritable verdict refusal: %v", err)
				}
				if !strings.Contains(err.Error(), "finding 1 has invalid severity") {
					t.Fatalf("refusal did not name the finding index: %v", err)
				}
				for _, severity := range pluginreview.OrderedSeverities {
					if !strings.Contains(err.Error(), severity) {
						t.Errorf("refusal missing accepted severity %s: %v", severity, err)
					}
				}
				if _, err := store.GetLatestDesignAttestation(t.Context(), design.ID); !errors.Is(err, model.ErrNotFound) {
					t.Fatalf("blank severity wrote attestation: %v", err)
				}
				b4ServiceSame(t, before, b4ServiceGet(t, store, task.ID))
			})
		}
	}
}
