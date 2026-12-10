package pluginserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/daemon/runstate"
)

func TestAdhocReferenceReviewerWithoutRunStateStorage(t *testing.T) {
	t.Parallel()
	reviewerReferenceFixture(t)
}
func TestAdhocReferenceStagePinOrdering(t *testing.T) {
	t.Parallel()
	reviewerReferenceFixture(t)
}

func reviewerReferenceFixture(t *testing.T) {
	t.Helper()
	f := newCoordFixture(t)
	hooks, publication := prepareAdhocDesignPublication(t, f)
	author, err := hooks.Invoke(t.Context(), publication)
	if err != nil {

		t.Fatal(err)
	}
	if author.Review != "pending" {
		t.Fatalf("author structural precondition did not pass: %s", author.Review)
	}
	g, b := f.adapter.Grant, f.adapter.Binding
	w, err := runstate.NewAdhocWriter(t.Context(), runstate.New(filepath.Join(f.root, ".weft", "daemon.db")), f.host, g, &b, executor.RunStateWorkflow{Name: "fixture-workflow", Version: "1", SHA256: publication.Binding.WorkflowDigest}, nil)
	if err != nil {
		t.Fatal(err)
	}
	verdict, err := json.Marshal(map[string]any{"version": 1, "stored_ref": author.StoredRef, "revision": author.Revision, "structural_review_id": author.Receipt, "verdict": "APPROVED", "findings": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	r := executor.ArtifactRequest{Version: 1, Phase: "publish", Hook: process.ArtifactHook{Version: 1, Handler: "design.attest", Params: map[string]string{"revision_target": "needs_design"}}, Binding: publication.Binding, ExpectedRevision: author.Revision, StoredRef: author.StoredRef,
		Inputs:  []executor.ArtifactInput{{Binding: publication.Binding, Hook: publication.Hook, StoredRef: author.StoredRef, Revision: author.Revision, Receipt: author.Receipt}},
		Outputs: []process.OutputArtifact{{Name: "design_verdict", Path: ".weft/artifacts/design-verdict.json", MediaType: "application/json"}}, Files: []executor.ArtifactFile{{Name: "design_verdict", Path: ".weft/artifacts/design-verdict.json", Content: verdict}}}
	r.Binding.Actor, r.Binding.Stage, r.Binding.Visit = "spawned-reviewer", "review", 2
	executor.SealArtifactRequest(&r)
	ctx := executor.WithLeaseBinding(t.Context(), g.Binding())
	mutations := []executor.RunStateMutation{
		{Kind: "init"},
		{Kind: "begin_visit", Stage: "compose", Anchor: "compose", ActorRef: b.ActorID, SelectedEngine: "fixture", Mode: "engine"},
		{Kind: "observe_session", Visit: 1, Session: executor.AffinitySession{Engine: "fixture", SessionID: "author-session", Principal: b.ActorID}},
		{Kind: "complete_visit", Visit: 1},
		{Kind: "begin_visit", Stage: r.Binding.Stage, ActorRef: r.Binding.Actor, SelectedEngine: "fixture", IndependentOf: "compose", Mode: "engine", ArtifactDeclarationDigest: executor.ArtifactDeclarationDigest(process.State{Outputs: r.Outputs, ArtifactHook: &r.Hook})},
		{Kind: "observe_session", Visit: 2, Session: executor.AffinitySession{Engine: "fixture", SessionID: "reviewer-session", Principal: r.Binding.Actor}},
	}
	for revision, mutation := range mutations {
		if _, err = w.Apply(ctx, uint64(revision), mutation); err != nil {
			t.Fatalf("stage fixture mutation %s: %v", mutation.Kind, err)
		}
	}
	original := f.adapter.Call
	witnessed := false
	f.adapter.Call = func(callCtx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != daemonproto.MethodTaskAdhocApply {
			return original(callCtx, method, raw)
		}
		p, e := daemonproto.DecodeAdhocEffectRequest(method, raw)
		if e != nil {
			return nil, e
		}
		if p.Operation.Stage == nil {
			t.Fatal("independent reviewer had no signed stage witness")
		}
		witnessed = true
		// Exercise every signed fact using the one actual, valid reviewer
		// fixture. Decode independent pointer values before each mutation.
		fields := reflect.TypeOf(*p.Operation.Stage)
		for n := 0; n < fields.NumField(); n++ {
			name := fields.Field(n).Name
			t.Run("signed-stage-"+name, func(t *testing.T) {
				copyRaw, err := json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				changed, err := daemonproto.DecodeAdhocEffectParams(copyRaw)
				if err != nil {
					t.Fatal(err)
				}
				field := reflect.ValueOf(changed.Operation.Stage).Elem().FieldByName(name)
				switch field.Kind() {
				case reflect.String:
					field.SetString(field.String() + "other")
				case reflect.Bool:
					field.SetBool(!field.Bool())
				case reflect.Uint64:
					field.SetUint(field.Uint() + 1)
				case reflect.Int:
					field.SetInt(field.Int() + 1)
				default:
					t.Fatal("unhandled stage field", name)
				}
				if _, err = daemonproto.AuthenticateAdhocEffectReference(changed, daemonproto.AdhocEffectTrust{Scope: p.Operation.Scope, Keys: f.adapter.Bootstrap.Keys}); err == nil {
					t.Fatal("changed signed stage fact authenticated", name)
				}
			})
		}
		if _, e = w.Apply(ctx, uint64(len(mutations)), executor.RunStateMutation{Kind: "complete_visit", Visit: 2}); e == nil {
			t.Fatal("stage closure overtook issued reviewer reference")
		}
		path := filepath.Join(f.root, ".weft", "daemon.db")
		moved := filepath.Join(t.TempDir(), "host-only.db")
		if e = os.Rename(path, moved); e != nil {
			return nil, e
		}
		defer func() {
			if e := os.Rename(moved, path); e != nil {
				t.Error(e)
			}
		}()
		if _, e = os.Stat(path); !os.IsNotExist(e) {
			t.Fatal("RunState path absence control failed")
		}
		return original(callCtx, method, raw)
	}
	ack, err := hooks.Invoke(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if !witnessed || ack.Review != "approved" || ack.Receipt == "" {
		t.Fatalf("missing revision-bound reviewer effect: %+v", ack)
	}
	attestation, err := f.store.GetLatestDesignAttestation(ctx, author.StoredRef)
	if err != nil {
		t.Fatal(err)
	}
	if attestation.ReviewerID != r.Binding.Actor || attestation.Verdict != "APPROVED" {
		t.Fatal("signed reviewer did not persist actual attestation")
	}
	if _, err = w.Apply(ctx, uint64(len(mutations)), executor.RunStateMutation{Kind: "complete_visit", Visit: 2}); err != nil {
		t.Fatal("resolved stage pin did not permit closure:", err)
	}
}
