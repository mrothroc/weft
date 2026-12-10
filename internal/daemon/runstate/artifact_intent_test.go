package runstate

import (
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

func intentRequest(c executor.RunStateContext, visit uint64, actor string) executor.ArtifactRequest {
	r := executor.ArtifactRequest{Version: 1, Phase: "publish", Hook: process.ArtifactHook{Version: 1, Handler: "opaque"}, Outputs: []process.OutputArtifact{{Name: "report", Path: ".weft/artifacts/report.md"}}, Files: []executor.ArtifactFile{{Name: "report", Content: []byte("body"), Digest: "d"}}, Binding: executor.ArtifactBinding{RunID: c.Run.RunID, Attempt: c.Run.Attempt, Generation: c.Run.Lease.Generation, TaskRef: c.Subject.TaskRef, Actor: actor, WorkflowDigest: c.Workflow.SHA256, Stage: "work", Visit: visit}}
	executor.SealArtifactRequest(&r)
	return r
}

// TestRunStateArtifactIntent: the sealed request of an in-flight author or
// reviewer visit can be journaled as recovery evidence; the visit stays in
// flight, a malformed or foreign intent refuses, and complete_visit replaces
// the intent with the acknowledged output.
func TestRunStateArtifactIntent(t *testing.T) {
	c := testContext()
	w := testWriter(t, New(filepath.Join(t.TempDir(), "daemon.db")), c)
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	apply(t, w, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "work", ActorRef: c.AuthorRef, Mode: "engine"})
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, ExecutionID: c.ExecutionID, TaskID: c.Subject.TaskRef})
	good, err := executor.ArtifactIntent(intentRequest(c, 1, c.AuthorRef))
	if err != nil {
		t.Fatal(err)
	}
	tampered := good
	tampered.Digest = "other"
	foreignActor, _ := executor.ArtifactIntent(intentRequest(c, 1, "someone-else"))
	otherVisit, _ := executor.ArtifactIntent(intentRequest(c, 2, c.AuthorRef))
	completed := executor.RunStateArtifact{Reference: "inline:sha256:x", Digest: "x", Content: "{}"}
	for name, output := range map[string]executor.RunStateArtifact{"tampered digest": tampered, "foreign actor": foreignActor, "other visit": otherVisit, "not an intent": completed} {
		if _, err := w.Apply(ctx, 2, executor.RunStateMutation{Kind: "artifact_intent", Visit: 1, Output: output}); !errors.Is(err, ErrConflict) {
			t.Fatalf("%s intent accepted: %v", name, err)
		}
	}
	apply(t, w, 2, executor.RunStateMutation{Kind: "artifact_intent", Visit: 1, Output: good})
	state, err := w.Load(t.Context(), c.Run.RunID)
	if err != nil || state.StageVisits[0].Status != "in_flight" || state.StageVisits[0].Output != good {
		t.Fatalf("intent not journaled on the in-flight visit: %+v %v", state.StageVisits, err)
	}
	apply(t, w, 3, executor.RunStateMutation{Kind: "complete_visit", Visit: 1, Output: completed})
	state, _ = w.Load(t.Context(), c.Run.RunID)
	if state.StageVisits[0].Status != "complete" || state.StageVisits[0].Output != completed {
		t.Fatalf("completion did not replace the intent: %+v", state.StageVisits[0])
	}
	if _, err := w.Apply(ctx, 4, executor.RunStateMutation{Kind: "artifact_intent", Visit: 1, Output: good}); !errors.Is(err, ErrConflict) {
		t.Fatalf("intent accepted on a completed visit: %v", err)
	}
}
