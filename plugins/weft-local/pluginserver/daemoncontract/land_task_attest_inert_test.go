package daemoncontract_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/landqueue"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func TestLandLegacyPathRefusesTaskAttestation(t *testing.T) {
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

	p, err := weftlocal.New(filepath.Join(t.TempDir(), "sdlc.db"), weftlocal.WithProjectRoot(root))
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
	cmd := service.TaskCodeAttestCommand{TaskID: task.ID, StaticReviewID: reply.ID, RunID: complete.Run.RunID, CodeAttestCommand: service.CodeAttestCommand{InputID: reply.Input, ReviewerID: "reader", ReviewerKind: "human", Disposition: "approved", Summary: "Reviewed every blob"}}
	issued, err := service.NewReleaseCodeAttestService(p.Store()).AttestTask(ctx, tasks(p.Store()), root, func(path string) (string, bool) { return root, path == root }, cmd)
	if err != nil {
		t.Fatal(err)
	}
	// Both public transports must replay the same service judgment.
	for _, proxied := range []bool{false, true} {
		args := map[string]string{"task_id": task.ID, "run_id": cmd.RunID, "static_review_id": reply.ID, "input_id": reply.Input, "reviewer_id": cmd.ReviewerID, "reviewer_kind": cmd.ReviewerKind, "disposition": cmd.Disposition, "summary": cmd.Summary}
		component, method := "code", "attest_task"
		payload, err := json.Marshal(args)
		if proxied {
			args["action"] = method
			component, method = "tools", "handle"
			payload, err = json.Marshal(map[string]any{"tool": "code", "arguments": args})
		}
		if err != nil {
			t.Fatal(err)
		}
		raw, err := registry.HandleRequest(ctx, "", component, method, payload)
		if err != nil {
			t.Errorf("%s replay: %v", component, err)
			continue
		}
		var result struct {
			ID     string `json:"review_result_id"`
			Replay bool   `json:"idempotent"`
		}
		if err := json.Unmarshal(raw, &result); err != nil || result.ID != issued.Row.ID || !result.Replay {
			t.Errorf("replay via %s: %s %v", component, raw, err)
		}
	}
	row, err := p.Store().GetReviewResult(ctx, issued.Row.ID)
	if err != nil || row.Verdict != "approved" {
		t.Fatalf("expected persisted approval: %v", err)
	}
	var envelope struct {
		Review releasecode.TaskEvidence `json:"review"`
	}
	if err := json.Unmarshal([]byte(row.EvidenceJSON), &envelope); err != nil {
		t.Fatal(err)
	}
	if err := envelope.Review.VerifyResult(ctx, project.ID, common, base, head); err != nil {
		t.Fatal(err)
	}
	client := landqueue.AdmissionClient{Router: landReviewRouter(t, registry, "gates", "storage"), Scope: scope}
	policy := landqueue.AdmissionPolicy{Review: client.Review, Resolver: landReviewTestResolver{engine: landqueue.EngineEvidence{
		Source: source, Reference: complete.OperationID, Run: wire.LandRunEvidence{RunID: complete.Run.RunID, Attempt: complete.Run.Attempt, ReceiptRef: complete.OperationID, OwnerScope: &owner, Actor: complete.ActorID},
	}}}
	item := landqueue.Item{Key: "result", Run: &landqueue.RunReference{ID: complete.Run.RunID, Attempt: int(complete.Run.Attempt)}, ReviewRef: row.ID}
	for _, input := range []json.RawMessage{nil, json.RawMessage(fmt.Sprintf(`{"task_id":%q}`, task.ID))} {
		item.OwnerInput = input
		if _, failure := policy.Admit(ctx, item); failure == nil || failure.Reason != landqueue.MissingReviewVerdict {
			t.Fatalf("legacy input %s must refuse task attestation: %+v", input, failure)
		}
	}
	// Control for the same actor, interval and task on the existing flat path.
	flat, err := p.Store().CreateReviewResult(ctx, fixtureReviewRow(t, task.ID, "approved", envelope.Review))
	if err != nil {
		t.Fatal(err)
	}
	item.ReviewRef = flat.ID
	if _, failure := policy.Admit(ctx, item); failure != nil {
		t.Fatalf("flat positive control: %+v", failure)
	}
}
