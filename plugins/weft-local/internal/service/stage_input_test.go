package service_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/sqlitetest"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
)

type signedInput struct {
	draftRun
	t *testing.T
}

func (s signedInput) Contract(context.Context) error { return nil }
func (s signedInput) Invoke(_ context.Context, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	return *s.apply(s.t, "artifact", &r), nil
}
func TestRunHandoffRerunAfterFailedDesignImplementsApprovedDesign(t *testing.T) {
	d, old := failedDraft(t)
	s := d.coord.Store.(*sqlite.SQLiteStore)
	a := d.apply(t, "artifact", &executor.ArtifactRequest{Phase: "prepare"})
	pub := d.publication(a.Revision)
	for i, f := range pub.Files {
		switch f.Name {
		case "implementation_plan":
			pub.Files[i].Content = []byte("<phases>Implement the replacement and verify the tests.</phases>")
		case "proposed_solution":
			pub.Files[i].Content = append(f.Content, []byte("<alternatives_considered>Reject stale drafts instead of merging authors.</alternatives_considered>")...)
		}
	}
	saved := d.apply(t, "artifact", pub)
	if saved.StoredRef == old.StoredRef {
		t.Fatal("draft not replaced")
	}
	d.apply(t, "fail", nil)
	d.apply(t, "release", nil)
	id := d.scope.TaskRef
	sqlitetest.ForceTaskStatus(t, s, id, "design_ready", "")
	svc := service.NewDesignAttestationService(s, d.coord.TaskService(s))
	approved, err := svc.Attest(t.Context(), service.DesignAttestationCommand{TaskID: id, StructuralReviewID: saved.Receipt, ReviewerID: "independent", ReviewerKind: "agent", Verdict: model.DesignAttestationApproved})
	if err != nil {
		t.Fatal(err)
	}
	quest, err := runtimeexecutor.NewHydrator(s).Hydrate(t.Context(), map[string]any{"task_id": id})
	if err != nil {
		t.Fatal(err)
	}
	quest.Task.Description = "Design only now. Revise the previous six artifacts."
	spec, err := json.Marshal(quest)
	if err != nil {
		t.Fatal(err)
	}
	d.actor = "third"
	d.apply(t, "reserve", nil)
	d.apply(t, "activate", nil)
	op := d.request(t, "fail", nil).Operation
	calls, got, err := service.RunStageProbe(t, signedInput{d, t}, executor.ArtifactBinding{Actor: d.actor, RunID: op.Run.RunID, Generation: "1", TaskRef: id, WorkflowDigest: "sha"}, spec)
	quest.Context.Extra = nil
	if err != nil || calls != 1 || json.Unmarshal(got, quest) != nil {
		t.Fatal(calls, err)
	}
	prompt := quest.Task.Description
	if !strings.Contains(prompt, "Design is complete and approved") || !strings.Contains(prompt, "implementation stage") || !strings.Contains(prompt, designapproval.ArtifactRevision(approved.Design)) || strings.Count(prompt, approved.Design.Content) != 1 || quest.Context.Extra[runtimeexecutor.WeftLocalDesignKey] != nil || !strings.Contains(prompt, "Ignore earlier directions") || strings.Contains(prompt, "first detailed") {
		t.Fatalf("missing approved handoff %s", prompt)
	}
}
