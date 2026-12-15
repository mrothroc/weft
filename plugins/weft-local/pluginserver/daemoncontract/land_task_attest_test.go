package daemoncontract_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

type pinnedFixture struct {
	ctx      context.Context
	registry *pluginserver.Registry
	store    *sqlite.SQLiteStore
	req      wire.LandAdmitRequest
	envelope releasecode.TaskAttestationV1
}

func newPinnedFixture(t *testing.T, verdict string) *pinnedFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "weft/lease/result")
	git("commit", "-q", "--allow-empty", "-m", "base")
	base := git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "change.go"), []byte("package result\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "change.go")
	git("commit", "-qm", "result")
	head := git("rev-parse", "HEAD")
	common := filepath.Join(root, ".git")
	source := wire.GitLandSource{Repository: common, Ref: "refs/heads/weft/lease/result", BaseOID: base, HeadOID: head}

	store, err := sqlite.New(filepath.Join(t.TempDir(), "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	registry := pluginserver.NewRegistry()
	if _, err := pluginserver.RegisterStdioHandlers(registry, p, nil); err != nil {
		t.Fatal(err)
	}
	scope := wire.GitLandScope{Project: root, Repository: common, TargetRef: "refs/heads/main"}

	project, err := p.Store().CreateProject(t.Context(), model.CreateProject{Name: "Landing fixture"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := p.Store().CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "Review the result"})
	if err != nil {
		t.Fatal(err)
	}
	storeID, err := sqlite.AdhocStoreID(t.Context(), p.Store())
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := transport.WithRequestRuntimeContext(t.Context(), json.RawMessage(`{"version":1,"recipient":{"plugin_id":"weft-local","discovery_source":"project"},"component_owners":{"gates":{"plugin_id":"weft-local","discovery_source":"project"}},"capabilities":{"review:code":[{"plugin_id":"weft-local","discovery_source":"project","component":"gates"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	attachment := wire.AdhocAttachmentScope{Audience: "weft-local", ProviderNamespace: "local:" + storeID, StoreID: storeID, ProviderPartition: "local", SourceRoot: root}
	var owner wire.AdhocEffectScope
	if err := storage.ReadTx(ctx, p.Store(), func(tx storage.Store) error {
		var err error
		owner, err = sqlite.AdhocTaskScope(ctx, tx, attachment, task.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	issuer := conformancetest.NewAdhocIssuer(t)
	tasks := func(tx storage.Store) *service.TaskService {
		return service.NewTaskService(service.DepsFromFullStore(tx))
	}
	coord := service.AdhocTaskCoordinator{Store: p.Store(), Root: root, StoreID: storeID, Attachment: attachment, TaskService: tasks,
		Bootstrap: wire.AdhocIssuerBootstrap{Version: 1, Audience: attachment.Audience, Keys: issuer.Keys(attachment.Audience)}, Now: func() time.Time { return issuer.Now }}
	var complete wire.AdhocEffectReceipt
	for _, kind := range []string{"reserve", "activate", "complete", "release"} {
		op := issuer.Operation(owner, kind, kind)
		if kind == "complete" {
			ref := executor.WorkspaceResultRef{RepositoryCommonDir: common, Branch: source.Ref, BaseCommit: base, HeadCommit: head}
			op.Command, err = json.Marshal(wire.TaskAdhocCommand{Result: &executor.RunResult{Success: true, Output: "done", WorkspaceResultRef: &ref}})
			if err != nil {
				t.Fatal(err)
			}
		}
		result, err := coord.Apply(ctx, issuer.Sign(t, op))
		if err != nil || result.Receipt.Phase == "refused" {
			t.Fatalf("%s: %+v %v", kind, result.Receipt, err)
		}
		if kind == "complete" {
			complete = result.Receipt
		}
	}
	params, _ := json.Marshal(map[string]string{"task_id": task.ID, "base_ref": base, "guidance": "Review all files"})
	raw, err := registry.HandleRequest(ctx, "", "code", "review", params)
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		ID    string `json:"review_result_id"`
		Input string `json:"input_id"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil || reply.ID == "" {
		t.Fatalf("static review: %s %v", raw, err)
	}
	cmd := service.TaskCodeAttestCommand{TaskID: task.ID, StaticReviewID: reply.ID, RunID: complete.Run.RunID, CodeAttestCommand: service.CodeAttestCommand{InputID: reply.Input, ReviewerID: "reader", ReviewerKind: "human", Disposition: verdict, Summary: "Reviewed every blob"}}
	if verdict == "needs_revision" {
		cmd.Findings = []review.Finding{{Severity: "high", File: "change.go", Message: "Review the change"}}
	}
	issued, err := service.NewReleaseCodeAttestService(p.Store()).AttestTask(ctx, tasks(p.Store()), root, func(path string) (string, bool) { return root, path == root }, cmd)
	if err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(map[string]string{"task_id": task.ID, "review_ref": issued.Row.ID})
	if err != nil {
		t.Fatal(err)
	}
	req := wire.LandAdmitRequest{Scope: scope, ItemKey: "item", Source: source, OwnerInput: input, ReviewRef: issued.Row.ID,
		RunEvidence: wire.LandRunEvidence{RunID: complete.Run.RunID, Attempt: complete.Run.Attempt, ReceiptRef: complete.OperationID, OwnerScope: &owner, Actor: complete.ActorID}}
	git("checkout", "--detach", "-q", base)
	return &pinnedFixture{ctx, registry, store, req, issued.Evidence}
}

func (f *pinnedFixture) admit(t *testing.T, req wire.LandAdmitRequest, want wire.LandAdmitDisposition) wire.LandAdmitResponse {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	data, err := f.registry.HandleRequest(f.ctx, "", "storage", wire.MethodLandAdmit, raw)
	if err != nil {
		t.Fatal(err)
	}
	response, err := wire.DecodeLandAdmitResponse(data, req)
	if err != nil || response.Disposition != want {
		t.Fatalf("want %s, got %s (%v)", want, data, err)
	}
	return response
}

// Change only the native fixture's stored reviewer. Running through issuance
// would exercise its earlier guard and leave admission untested.
func (f *pinnedFixture) replaceEnvelope(t *testing.T, e releasecode.TaskAttestationV1) {
	t.Helper()
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(f.ctx, "UPDATE review_results SET evidence_json=? WHERE id=?", string(raw), f.req.ReviewRef); err != nil {
		t.Fatal(err)
	}
}

func TestLandRefusesSelfAttestedTaskReview(t *testing.T) {
	f := newPinnedFixture(t, "approved")
	f.admit(t, f.req, wire.LandAdmitted)
	for _, actor := range []string{f.req.RunEvidence.Actor, strings.ToUpper(f.req.RunEvidence.Actor), "  Fixture-Actor  "} {
		e := f.envelope
		e.Review.Actor, e.Attestation.SubmittedBy = actor, actor
		f.replaceEnvelope(t, e)
		f.admit(t, f.req, wire.LandMissingReviewVerdict)
	}
}

func TestLandPinnedAdmission(t *testing.T) {
	f := newPinnedFixture(t, "approved")
	f.admit(t, f.req, wire.LandAdmitted)
	task := f.req.RunEvidence.OwnerScope.TaskRef
	for _, input := range []string{`{"task_id":"` + task + `"}`, `{"review_ref":"` + f.req.ReviewRef + `"}`,
		`{"task_id":"` + task + `","review_ref":null}`, `{"task_id":"` + task + `","review_ref":""}`,
		`{"task_id":"` + task + `","review_ref":"wrong"}`, `{"task_id":"other","review_ref":"` + f.req.ReviewRef + `"}`,
		`{"extra":true,` + string(f.req.OwnerInput[1:])} {
		r := f.req
		r.OwnerInput = json.RawMessage(input)
		f.admit(t, r, wire.LandMissingReviewVerdict)
	}
	for _, alter := range []func(*wire.LandAdmitRequest){
		func(r *wire.LandAdmitRequest) { r.RunEvidence.RunID = "different" },
		func(r *wire.LandAdmitRequest) { r.RunEvidence.Attempt++ },
		func(r *wire.LandAdmitRequest) { r.RunEvidence.Actor = "other" },
		func(r *wire.LandAdmitRequest) { r.RunEvidence.ReceiptRef = "other" },
		func(r *wire.LandAdmitRequest) {
			scope := *r.RunEvidence.OwnerScope
			scope.TaskGeneration = "other"
			r.RunEvidence.OwnerScope = &scope
		},
		func(r *wire.LandAdmitRequest) { r.Source.Ref = "refs/heads/other" },
		func(r *wire.LandAdmitRequest) { r.Source.BaseOID = strings.Repeat("a", 40) },
		func(r *wire.LandAdmitRequest) { r.Source.HeadOID = strings.Repeat("b", 40) },
		func(r *wire.LandAdmitRequest) { r.Source.Repository = t.TempDir() },
		func(r *wire.LandAdmitRequest) { r.ReviewRef = f.envelope.Attestation.StaticReviewID },
	} {
		req := f.req
		alter(&req)
		f.admit(t, req, wire.LandMissingReviewVerdict)
	}
	for _, alter := range []func(*releasecode.TaskAttestationV1){
		func(e *releasecode.TaskAttestationV1) { e.Attestation.InputID = "wrong" },
		func(e *releasecode.TaskAttestationV1) { e.Attestation.StaticAttemptID = "wrong" },
		func(e *releasecode.TaskAttestationV1) { e.Attestation.FindingsDigest = "wrong" },
		func(e *releasecode.TaskAttestationV1) { e.Attestation.HistoryID = "wrong" },
		func(e *releasecode.TaskAttestationV1) { e.Attestation.Verdict = "rejected" },
		func(e *releasecode.TaskAttestationV1) { e.Review.Files = nil },
	} {
		e := f.envelope
		alter(&e)
		f.replaceEnvelope(t, e)
		f.admit(t, f.req, wire.LandMissingReviewVerdict)
	}
	f.replaceEnvelope(t, f.envelope)
	f.admit(t, f.req, wire.LandAdmitted)
	if _, err := f.store.CreateReviewResult(f.ctx, model.CreateReviewResult{TaskID: task, ReviewType: "code", Verdict: "approved", FindingsJSON: "[]", EvidenceJSON: "{}"}); err != nil {
		t.Fatal(err)
	}
	f.admit(t, f.req, wire.LandMissingReviewVerdict)
	for _, verdict := range []string{"rejected", "needs_revision"} {
		adverse := newPinnedFixture(t, verdict)
		adverse.admit(t, adverse.req, wire.LandReviewNotApproved)
	}
}

func TestLandLegacyTaskOnlyOwnerInputUnchanged(t *testing.T) {
	f := newPinnedFixture(t, "approved")
	req := f.req
	task := req.RunEvidence.OwnerScope.TaskRef
	req.OwnerInput = json.RawMessage(`{"task_id":"` + task + `"}`)
	req.ReviewRef = f.envelope.Attestation.StaticReviewID
	result := f.admit(t, req, wire.LandMissingReviewVerdict)
	if !strings.Contains(result.Detail, "independent, complete review") {
		t.Fatal(result)
	}
	for _, tc := range []struct {
		actor, verdict string
		want           wire.LandAdmitDisposition
	}{
		{"reader", "approved", wire.LandAdmitted},
		{"reader", "rejected", wire.LandReviewNotApproved},
		{req.RunEvidence.Actor, "approved", wire.LandMissingReviewVerdict},
		{strings.ToUpper(req.RunEvidence.Actor), "approved", wire.LandAdmitted},
	} {
		e := f.envelope.Review
		e.Actor = tc.actor
		e.Request = nil
		row, err := f.store.CreateReviewResult(f.ctx, fixtureReviewRow(t, task, tc.verdict, e))
		if err != nil {
			t.Fatal(err)
		}
		req.ReviewRef = row.ID
		f.admit(t, req, tc.want)
	}
	req.OwnerInput = json.RawMessage(`{"task_id":"wrong"}`)
	if got := f.admit(t, req, wire.LandMissingReviewVerdict); !strings.Contains(got.Detail, "owner input does not match") {
		t.Fatal(got)
	}
}
