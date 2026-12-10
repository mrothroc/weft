package runstate

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

func TestStageBindingAdmission(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	c := testContext()
	digest := sha256.Sum256([]byte(c.Run.Lease.Token))
	r := executor.ArtifactRequest{Phase: "publish", Hook: process.ArtifactHook{Version: 1, Handler: "opaque"}, Binding: executor.ArtifactBinding{RunID: c.Run.RunID, Attempt: c.Run.Attempt, Generation: c.Run.Lease.Generation, TaskRef: c.Subject.TaskRef, Actor: "spawned-reviewer", WorkflowDigest: c.Workflow.SHA256, Stage: "inspect", Visit: 1}}
	state := executor.RunState{RunID: c.Run.RunID, Context: c, AffinitySessions: map[string]executor.AffinitySession{"compose": {Principal: c.AuthorRef, SessionID: "author-session"}}, StageVisits: []executor.RunStateVisit{{Status: "in_flight", Stage: "inspect", ActorRef: r.Binding.Actor, SelectedEngine: "engine", IndependentOf: "compose", Mode: "engine", ExecutionID: c.ExecutionID, Attempt: c.Run.Attempt, Generation: c.Run.Lease.Generation, GrantFingerprint: hex.EncodeToString(digest[:]), ArtifactDeclarationDigest: executor.ArtifactDeclarationDigest(process.State{ArtifactHook: &r.Hook}), Session: executor.AffinitySession{Engine: "engine", Principal: r.Binding.Actor, SessionID: "review-session"}}}}
	if err := ValidateStageBinding(state, r, c.AuthorRef, c.Run, c.ExecutionID); err != nil {
		t.Fatal("valid observed reviewer refused", err)
	}
	for _, change := range []string{"author", "grant", "stage", "visit", "effect", "unobserved", "same-session", "engine", "completed", "run", "task", "parent", "workflow", "context-execution", "attempt", "generation", "visit-actor", "visit-attempt", "visit-generation", "visit-execution", "independent", "anchor", "mode", "session-principal"} {
		t.Run(change, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			copyState := state
			copyState.StageVisits = append([]executor.RunStateVisit(nil), state.StageVisits...)
			request := r
			switch change {
			case "run":
				copyState.RunID = "other"
			case "task":
				copyState.Context.Subject.TaskRef = "other"
			case "parent":
				copyState.Context.AuthorRef = "other"
			case "workflow":
				copyState.Context.Workflow.SHA256 = "other"
			case "context-execution":
				copyState.Context.ExecutionID = "other"
			case "attempt":
				request.Binding.Attempt++
				copyState.StageVisits[0].Attempt = request.Binding.Attempt
			case "generation":
				request.Binding.Generation = "2"
				copyState.StageVisits[0].Generation = request.Binding.Generation
			case "visit-actor":
				copyState.StageVisits[0].ActorRef = "other"
			case "visit-attempt":
				copyState.StageVisits[0].Attempt++
			case "visit-generation":
				copyState.StageVisits[0].Generation = "2"
			case "visit-execution":
				copyState.StageVisits[0].ExecutionID = "other"
			case "independent":
				copyState.StageVisits[0].IndependentOf = ""
				copyState.AffinitySessions = map[string]executor.AffinitySession{"": state.AffinitySessions["compose"]}
			case "anchor":
				copyState.StageVisits[0].Anchor = "other"
			case "mode":
				copyState.StageVisits[0].Mode = "other"
			case "session-principal":
				copyState.StageVisits[0].Session.Principal = "other"
			case "author":
				request.Binding.Actor = c.AuthorRef
				copyState.StageVisits[0].ActorRef = c.AuthorRef
			case "grant":
				copyState.StageVisits[0].GrantFingerprint = "different"
			case "stage":
				request.Binding.Stage = "different"
			case "visit":
				request.Binding.Visit = 2
			case "effect":
				request.Hook.Handler = "different"
			case "unobserved":
				copyState.StageVisits[0].Session.SessionID = ""
			case "same-session":
				copyState.StageVisits[0].Session.SessionID = "author-session"
			case "engine":
				copyState.StageVisits[0].Session.Engine = "different"
			case "completed":
				copyState.StageVisits[0].Status = "complete"
			}
			if err := ValidateStageBinding(copyState, request, c.AuthorRef, c.Run, c.ExecutionID); err == nil {
				t.Fatal("forged or stale stage binding accepted")
			}
		})
	}
}
