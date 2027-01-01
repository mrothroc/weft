package service

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

func TestImplementationRunRefusesOversizedApprovedDesign(t *testing.T) {
	svc, store, task, d, c := attestationFixture(t, model.TaskStatusDesignReady)
	body := strings.Repeat("x", executor.MaxArtifactBytes+1)
	d, err := store.UpdateDesign(t.Context(), d.ID, model.UpdateDesign{Content: &body})
	if err != nil {
		t.Fatal(err)
	}
	c.StructuralReviewID = attestationStructural(t, store, d, review.StructuralPreconditionPassed).ID
	if _, err := svc.Attest(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	q, err := runtimeexecutor.NewHydrator(store).Hydrate(t.Context(), map[string]any{"task_id": task.ID})
	if err != nil {
		t.Fatal(err)
	}
	spec, err := json.Marshal(q)
	if err != nil || strings.Contains(string(spec), body) {
		t.Fatal("oversize hydration", err)
	}
	h := &protectedHook{store: store}
	calls, _, err := RunStageProbe(t, h, executor.ArtifactBinding{RunID: "fresh", Actor: "actor", TaskRef: task.ID, Generation: "1", WorkflowDigest: "sha"}, spec)
	var failure *executor.ArtifactError
	if calls != 0 || !errors.As(err, &failure) || failure.Reason != "ARTIFACT_TOO_LARGE" {
		t.Fatal(calls, err)
	}
}

func TestStageInputNoDesign(t *testing.T) {
	_, store, task := b4ServiceFixture(t)
	q, err := runtimeexecutor.NewHydrator(store).Hydrate(t.Context(), map[string]any{"task_id": task.ID})
	if err != nil {
		t.Fatal(err)
	}
	spec, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	h := &protectedHook{store: store}
	calls, got, err := RunStageProbe(t, h, executor.ArtifactBinding{RunID: "fresh", Actor: "actor", TaskRef: task.ID, Generation: "1", WorkflowDigest: "sha"}, spec)
	prompt := workflow.NewPromptContextExtractor().Extract(got).Description
	if err != nil || calls != 1 || h.calls != 1 || prompt == "" || strings.Contains(prompt, "Stage input") || strings.Contains(prompt, implementationInstruction) {
		t.Fatalf("calls=%d hooks=%d prompt=%s err=%v", calls, h.calls, prompt, err)
	}
}

func TestStageInputRejectsChangedApproval(t *testing.T) {
	svc, store, task, d, c := attestationFixture(t, model.TaskStatusDesignReady)
	h := &protectedHook{store: store}
	r := executor.ArtifactRequest{Version: 1, Phase: "prepare", Binding: executor.ArtifactBinding{Stage: "in_progress", Actor: "actor", TaskRef: task.ID}, Hook: process.ArtifactHook{Version: 1, Handler: executor.StageInputHandler}}
	conflict := func() {
		t.Helper()
		_, err := h.Invoke(t.Context(), r)
		var failure *executor.ArtifactError
		if !errors.As(err, &failure) || failure.Reason != "ARTIFACT_REVISION_CONFLICT" {
			t.Fatalf("expected conflict, got %v", err)
		}
	}
	conflict()
	if _, err := svc.Attest(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	a, err := h.Invoke(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	r.Phase, r.StoredRef, r.ExpectedRevision = "read", a.StoredRef, designArtifactRevision(d)
	conflict()
	r.ExpectedRevision = a.Revision
	changed := "later version"
	if _, err := store.UpdateDesign(t.Context(), d.ID, model.UpdateDesign{Content: &changed}); err != nil {
		t.Fatal(err)
	}
	conflict()
}
