package runstate

import (
	"testing"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
)

func TestFreshLaunchAdmission(t *testing.T) {
	c := testContext()
	a := executor.AffinitySession{Principal: c.AuthorRef, SessionID: "original", Engine: "first"}
	s := executor.RunState{RunID: c.Run.RunID, Context: c, Revision: 1, AffinitySessions: map[string]executor.AffinitySession{"compose": a}}
	r := executor.ArtifactRequest{Phase: "prepare", Hook: process.ArtifactHook{Version: 1, Handler: "opaque"}, Binding: executor.ArtifactBinding{RunID: s.RunID, Attempt: c.Run.Attempt, Generation: c.Run.Lease.Generation, TaskRef: c.Subject.TaskRef, Actor: "second", WorkflowDigest: c.Workflow.SHA256, Stage: "inspect", Visit: 1}}
	begin := executor.RunStateMutation{Kind: "begin_visit", Mode: "fresh_process", Stage: r.Binding.Stage, IndependentOf: "compose", ActorRef: r.Binding.Actor, SelectedEngine: "other", Adapter: executor.FreshProcessAdapter, ArtifactDeclarationDigest: executor.ArtifactDeclarationDigest(process.State{ArtifactHook: &r.Hook})}
	bad := begin
	bad.SelectedEngine = a.Engine
	if update(&s, c, bad) == nil {
		t.Fatal("same engine accepted")
	}
	if err := update(&s, c, begin); err != nil {
		t.Fatal(err)
	}
	var op daemonproto.AdhocEffectOperation
	op.Scope = daemonproto.AdhocEffectScope{SourceRoot: c.ScopeID, StoreID: c.Subject.Store, TaskRef: c.Subject.TaskRef}
	op.Run = daemonproto.AdhocRunBinding{RunID: s.RunID, Attempt: c.Run.Attempt, Placement: "adhoc"}
	op.LeaseGeneration, op.LeaseFingerprint, op.ExecutionID, op.ActorID = c.Run.Lease.Generation, s.StageVisits[0].GrantFingerprint, c.ExecutionID, c.AuthorRef
	witness := func() (*daemonproto.AdhocStageWitness, error) {
		return daemonproto.NewAdhocStageWitness(s, r, c.AuthorRef, c.Run, c.ExecutionID, op.LeaseFingerprint)
	}
	check := func(w *daemonproto.AdhocStageWitness) error { return daemonproto.ValidateAdhocStageWitness(*w, op, r) }
	w, err := witness()
	if err != nil || check(w) != nil || w.Version != 2 || w.SessionDistinctFromAnchor || w.LaunchNonce != "" {
		t.Fatalf("prepare: %v %+v", err, w)
	}
	r.Phase = "publish"
	if _, err = witness(); err == nil {
		t.Fatal("issued without launch")
	}
	if check(w) == nil {
		t.Fatal("accepted without launch")
	}
	observe := executor.RunStateMutation{Kind: "observe_launch", Stage: begin.Stage, Visit: 1, ActorRef: begin.ActorRef, SelectedEngine: begin.SelectedEngine, Adapter: begin.Adapter, LaunchNonce: uuid.NewString()}
	complete := executor.RunStateMutation{Kind: "complete_visit", Visit: 1}
	if update(&s, c, complete) == nil {
		t.Fatal("completed without launch")
	}
	for _, change := range []string{"actor", "stage", "visit", "engine", "grant", "session", "empty"} {
		m, context := observe, c
		switch change {
		case "actor":
			m.ActorRef = "wrong"
		case "stage":
			m.Stage = "other"
		case "visit":
			m.Visit++
		case "engine":
			m.SelectedEngine = a.Engine
		case "grant":
			context.Run.Lease.Token = "other"
		case "session":
			m.Session = a
		case "empty":
			m.LaunchNonce = ""
		}
		if update(&s, context, m) == nil {
			t.Fatalf("accepted %s", change)
		}
	}
	if err := update(&s, c, observe); err != nil {
		t.Fatal(err)
	}
	if update(&s, c, observe) == nil {
		t.Fatal("overwrote evidence")
	}
	w, err = witness()
	if err != nil || check(w) != nil || w.LaunchNonce != observe.LaunchNonce || w.SessionPresent || s.AffinitySessions["compose"] != a {
		t.Fatalf("publish: %v %+v", err, w)
	}
	for _, change := range []string{"mixed", "actor", "engine", "kind", "version", "nonce"} {
		altered := *w
		switch change {
		case "mixed":
			altered.SessionPresent = true
		case "actor":
			altered.ActingActor = c.AuthorRef
		case "engine":
			altered.AnchorEngine = altered.SelectedEngine
		case "kind":
			altered.ProofKind = "independent_stage"
		case "version":
			altered.Version = 1
		case "nonce":
			altered.LaunchNonce = ""
		}
		if check(&altered) == nil {
			t.Fatalf("accepted altered %s", change)
		}
	}
	if err := update(&s, c, complete); err != nil {
		t.Fatal(err)
	}
	if update(&s, c, begin) == nil {
		t.Fatal("reused actor")
	}
	begin.ActorRef = "third"
	if err := update(&s, c, begin); err != nil {
		t.Fatal(err)
	}
	observe.ActorRef = begin.ActorRef
	observe.Visit++
	if update(&s, c, observe) == nil {
		t.Fatal("reused launch")
	}
}
