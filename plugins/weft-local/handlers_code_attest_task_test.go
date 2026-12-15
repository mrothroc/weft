package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

type taskAttestFixture struct {
	*adhocCompletionFixture
	p      *Plugin
	ctx    context.Context
	cmd    service.TaskCodeAttestCommand
	static *model.ReviewResult
	root   string
}

func newTaskAttest(t *testing.T) *taskAttestFixture {
	t.Helper()
	f := newAdhocCompletionFixture(t)
	root, err := filepath.EvalSymlinks(f.coord.Root)
	if err != nil {
		t.Fatal(err)
	}
	p := b4HandlerPlugin(t, f.store, WithProjectRoot(root))
	f.coord.Root = root
	a := daemonproto.AdhocAttachmentScope{Audience: "weft-local", ProviderNamespace: "local:" + f.coord.StoreID, StoreID: f.coord.StoreID, ProviderPartition: "local", SourceRoot: root}
	f.coord.Attachment = a
	f.coord.Bootstrap = daemonproto.AdhocIssuerBootstrap{Version: 1, Audience: a.Audience, Keys: f.issuer.Keys(a.Audience)}
	f.scope = a.Task(f.taskID, f.scope.TaskLifetime, f.scope.TaskGeneration)
	git := func(args ...string) { runDocRegionsGit(t, root, args...) }
	git("init", "-q", "-b", "weft/lease/result")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@example.invalid")
	git("config", "commit.gpgsign", "false")
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", name)
	}
	write("old.txt", "moved\n")
	write("edit.txt", "before\n")
	git("commit", "-qm", "base")
	base, err := releasecode.Head(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	git("mv", "old.txt", "new.txt")
	write("edit.txt", "after\n")
	git("commit", "-qm", "result")
	head, err := releasecode.Head(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	run := adhocRunResult()
	ref := run.WorkspaceResultRef
	ref.RepositoryCommonDir, ref.Branch, ref.BaseCommit, ref.HeadCommit = filepath.Join(root, ".git"), "refs/heads/weft/lease/result", base, head
	completion := f.complete(t, run).Receipt
	if completion.Phase != "closing" {
		t.Fatalf("complete: %+v", completion)
	}
	if r := f.apply(t, "release", "release", nil).Receipt; r.Phase != "closed" {
		t.Fatalf("release: %+v", r)
	}
	ctx, err := transport.WithRequestRuntimeContext(t.Context(), json.RawMessage(`{"version":1,"recipient":{"plugin_id":"weft-local","discovery_source":"project"},"component_owners":{"gates":{"plugin_id":"weft-local","discovery_source":"project"}},"capabilities":{"review:code":[{"plugin_id":"weft-local","discovery_source":"project","component":"gates"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	fixture := &taskAttestFixture{adhocCompletionFixture: f, p: p, ctx: ctx, root: root}
	fixture.cmd = service.TaskCodeAttestCommand{TaskID: f.taskID, RunID: completion.Run.RunID, CodeAttestCommand: service.CodeAttestCommand{ReviewerID: "reader", ReviewerKind: "human", Disposition: "approved", Summary: "Reviewed all changed blobs"}}
	fixture.review(t, base)
	return fixture
}

func (f *taskAttestFixture) review(t *testing.T, base string) {
	t.Helper()
	params, _ := json.Marshal(map[string]string{"action": "review", "task_id": f.taskID, "base_ref": base, "guidance": "Inspect all changes"})
	raw, err := f.p.HandleRequest(f.ctx, "code", params)
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		ID     string `json:"review_result_id"`
		Digest string `json:"input_id"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	row, err := f.store.GetReviewResult(f.ctx, reply.ID)
	if err != nil || row.Verdict != "approved" {
		t.Fatalf("static review %s: %v", raw, err)
	}
	digest := releasecode.Hash([]byte(row.EvidenceJSON))
	if reply.Digest != digest {
		t.Errorf("missing or incorrect static input_id: %q", reply.Digest)
	}
	f.static = row
	f.cmd.StaticReviewID, f.cmd.InputID = row.ID, reply.Digest
}

func TestAttestTaskAcceptsDefaultPolicy(t *testing.T) {
	f := newTaskAttest(t)
	result, err := f.submit(f.store, f.cmd)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Evidence.Attestation.PolicyDigest; got != "d050e4116f8ad32076a92f0f5dc8e76f2fcbd50fc601ee0fee1d7f9c2f4befe9" {
		t.Fatalf("attestation used unexpected policy %s", got)
	}
}

func TestAttestTaskRefusesOldDefaultDigest(t *testing.T) {
	f := newTaskAttest(t)
	e, err := releasecode.DecodeTaskEvidence(f.static.EvidenceJSON)
	if err != nil {
		t.Fatal(err)
	}
	e.Request.PolicyDigest = "dd29674a5f1ee6d20e889c4fe80fb42183eb02ba5de21b3b1e26efff8743be19"
	old, err := f.p.recordTaskCodeReview(f.ctx, f.taskID, e, f.static.Verdict, nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd := f.cmd
	cmd.StaticReviewID, cmd.InputID = old.ID, releasecode.Hash([]byte(old.EvidenceJSON))
	f.refuse(t, cmd, "policy_mismatch", model.ErrConflict)

	f.review(t, e.Base)
	fresh, err := f.submit(f.store, f.cmd)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Evidence.Review.Commit != e.Commit || fresh.Evidence.Attestation.PolicyDigest == e.Request.PolicyDigest {
		t.Fatal("expected a new policy digest at the original head")
	}
}

func (f *taskAttestFixture) submit(store storage.Store, cmd service.TaskCodeAttestCommand) (*service.TaskCodeAttestResult, error) {
	return service.NewReleaseCodeAttestService(store).AttestTask(f.ctx, f.p.services.entity.Tasks, f.root, f.p.reviewRootResolvedIfAllowed, cmd)
}
func (f *taskAttestFixture) count(t *testing.T, n int) {
	t.Helper()
	rows, err := f.store.ListReviewResults(f.ctx, storage.ReviewResultFilter{TaskID: f.taskID})
	if err != nil || len(rows) != n {
		t.Fatalf("expected %d reviews, got %d: %v", n, len(rows), err)
	}
}
func (f *taskAttestFixture) refuse(t *testing.T, c service.TaskCodeAttestCommand, want string, cause error) string {
	t.Helper()
	_, err := f.submit(f.store, c)
	var r *service.CodeAttestationRefusal
	if !errors.As(err, &r) || r.Rule != want || !errors.Is(err, cause) {
		t.Fatalf("want %s (%v), got %v", want, cause, err)
	}
	return r.Message
}
func TestAttestTaskRefusesSelfAttestedTaskReview(t *testing.T) {
	f := newTaskAttest(t)
	before, _ := f.store.ListStatusTransitions(f.ctx, storage.StatusLogFilter{TaskID: f.taskID})
	for _, kind := range []string{"human", "agent"} {
		for _, actor := range []string{"fixture-actor", "FIXTURE-ACTOR", "  Fixture-Actor  "} {
			c := f.cmd
			c.ReviewerID = actor
			c.ReviewerKind = kind
			if kind == "agent" {
				c.Model = "independent-model"
			}
			f.refuse(t, c, "reviewer_is_run_actor", model.ErrForbidden)
		}
	}
	f.count(t, 1)
	after, err := f.store.ListStatusTransitions(f.ctx, storage.StatusLogFilter{TaskID: f.taskID})
	if err != nil || len(before) == 0 || len(before) != len(after) {
		t.Fatal("history changed", err)
	}
	if _, err := f.submit(f.store, f.cmd); err != nil {
		t.Fatal(err)
	}
}
func TestAttestTaskRefusesLegacyStaticReview(t *testing.T) {
	f := newTaskAttest(t)
	c := f.cmd
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(f.static.EvidenceJSON), &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "task_request")
	raw, _ := json.Marshal(fields)
	row, err := f.store.CreateReviewResult(f.ctx, model.CreateReviewResult{TaskID: f.taskID, ReviewType: model.ReviewTypeCode, Verdict: "approved", EvidenceJSON: string(raw), FindingsJSON: "[]"})
	if err != nil {
		t.Fatal(err)
	}
	c.StaticReviewID = row.ID
	_, err = f.request(t, map[string]any{"static_review_id": row.ID, "input_id": nil})
	var refusal *ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != "CONFLICT" || refusal.Details["rule"] != "task_review_scope_unknown" || !strings.Contains(refusal.Message, "weft code review --task-id") {
		t.Errorf("legacy recovery: %v", err)
	}
	for _, input := range []string{"", releasecode.Hash(raw)} {
		c.InputID = input
		msg := f.refuse(t, c, "task_review_scope_unknown", model.ErrConflict)
		if !strings.Contains(msg, "weft code review --task-id") {
			t.Fatal(msg)
		}
	}
	f.count(t, 2)
}
func TestAttestTaskDigest(t *testing.T) {
	f := newTaskAttest(t)
	c := f.cmd
	c.InputID = strings.Repeat("0", 64)
	f.refuse(t, c, "stored_request_digest_mismatch", model.ErrConflict)
	f.count(t, 1)
}
func TestAttestTaskIssuesAndReplays(t *testing.T) {
	f := newTaskAttest(t)
	first, err := f.submit(f.store, f.cmd)
	if err != nil {
		t.Fatal(err)
	}
	row, err := f.store.GetReviewResult(f.ctx, first.Row.ID)
	if err != nil || first.Idempotent || row.ID == f.static.ID || row.TaskID != f.taskID || row.Verdict != "approved" || row.FindingsJSON != "[]" {
		t.Fatalf("bad receipt %+v %v", row, err)
	}
	var envelope struct {
		Version int                      `json:"task_attestation_version"`
		Review  releasecode.TaskEvidence `json:"review"`
		Proof   struct {
			Input     string `json:"input_id"`
			Actor     string `json:"implementing_actor"`
			Operation string `json:"operation_id"`
		} `json:"attestation"`
	}
	if err := json.Unmarshal([]byte(row.EvidenceJSON), &envelope); err != nil {
		t.Fatal(err)
	}
	e := envelope.Review
	if envelope.Version != 1 || e.Actor != "reader" || e.Evaluator != "independent" || len(e.Files) != 3 || envelope.Proof.Actor != "fixture-actor" || envelope.Proof.Operation != "complete" || envelope.Proof.Input != f.cmd.InputID {
		t.Fatalf("wrong attestation %s", row.EvidenceJSON)
	}
	if err := e.VerifyResult(f.ctx, e.ProjectID, filepath.Join(f.root, ".git"), e.Base, e.Commit); err != nil {
		t.Fatal(err)
	}
	c := f.cmd
	c.Summary = " " + c.Summary + " "
	c.Disposition = "APPROVED"
	again, err := f.submit(f.store, c)
	if err != nil || !again.Idempotent || again.Row.ID != row.ID {
		t.Fatalf("replay: %+v %v", again, err)
	}
	c.Summary = "different verdict rationale"
	f.refuse(t, c, "already_finalized", model.ErrConflict)
	f.count(t, 2)
}
func TestAttestTaskConcurrent(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		f := newTaskAttest(t)
		other, err := storeinit.OpenSQLite(filepath.Join(f.root, "sdlc.db"), f.root, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = other.Close() })
		type answer struct {
			r   *service.TaskCodeAttestResult
			err error
		}
		answers := make(chan answer, 2)
		for i, store := range []storage.Store{f.store, other} {
			c := f.cmd
			if conflict && i == 1 {
				c.Summary = "a different judgment"
			}
			go func() { r, err := f.submit(store, c); answers <- answer{r, err} }()
		}
		a, b := <-answers, <-answers
		if a.err != nil {
			a, b = b, a
		}
		if a.err != nil {
			t.Fatal(a.err)
		}
		if conflict {
			if !errors.Is(b.err, model.ErrConflict) {
				t.Fatalf("expected one conflict: %v", b.err)
			}
		} else if b.err != nil || a.r.Row.ID != b.r.Row.ID || a.r.Idempotent == b.r.Idempotent {
			t.Fatalf("expected identical result: %+v %+v", a, b)
		}
		f.count(t, 2)
	}
}
func TestAttestTaskRollback(t *testing.T) {
	f := newTaskAttest(t)
	db := f.store.(*sqlite.SQLiteStore).DB()
	if _, err := db.ExecContext(f.ctx, `CREATE TRIGGER abort_review AFTER INSERT ON review_results BEGIN SELECT RAISE(ABORT,'injected review failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.submit(f.store, f.cmd); err == nil || !strings.Contains(err.Error(), "injected review failure") {
		t.Fatalf("insertion did not reach trigger: %v", err)
	}
	f.count(t, 1)
}
func TestAttestTaskRequiresInput(t *testing.T) {
	f := newTaskAttest(t)
	c := f.cmd
	c.InputID = ""
	f.refuse(t, c, "input_id_required", model.ErrInvalid)
}

func (f *taskAttestFixture) request(t *testing.T, fields map[string]any) (json.RawMessage, error) {
	t.Helper()
	params := map[string]any{"action": "attest_task", "task_id": f.taskID, "run_id": f.cmd.RunID, "static_review_id": f.cmd.StaticReviewID, "input_id": f.cmd.InputID, "reviewer_id": f.cmd.ReviewerID, "reviewer_kind": "human", "summary": f.cmd.Summary, "disposition": "approved"}
	for k, v := range fields {
		params[k] = v
	}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return f.p.HandleRequest(f.ctx, "code", raw)
}
func TestAttestTaskHandler(t *testing.T) {
	f := newTaskAttest(t)
	finding := func(severity, file string) map[string]string {
		return map[string]string{"severity": severity, "file": file, "message": "adjust result"}
	}
	for _, fields := range []map[string]any{
		{"summary": " "}, {"reviewer_kind": "system"}, {"reviewer_kind": "agent"}, {"model": "forbidden"}, {"findings": nil}, {"findings": "[]"},
		{"reviewer_id": " evaluator/SYSTEM "}, {"reviewer_id": "Static"}, {"run_id": "forged"}, {"root": f.root}, {"trust_kind": "human"}, {"actor": "author"}, {"release_id": "wrong"},
		{"findings": []any{finding("HIGH", "new.txt")}}, {"findings": []any{finding("low", "elsewhere")}}, {"findings": []any{finding("fake", "edit.txt")}},
		{"disposition": "needs_revision"}, {"findings": []any{map[string]any{"severity": "low", "message": "data", "file": "edit.txt", "source": "system"}}},
	} {
		if raw, err := f.request(t, fields); err == nil {
			t.Fatalf("accepted %v: %s", fields, raw)
		}
	}
	_, err := f.request(t, map[string]any{"reviewer_id": " FIXTURE-actor "})
	var refusal *ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != "FORBIDDEN" || refusal.Details["rule"] != "reviewer_is_run_actor" {
		t.Fatalf("untyped refusal: %v", err)
	}
	f.count(t, 1)
	fields := map[string]any{"reviewer_kind": "agent", "model": "judge", "disposition": "needs_revision", "findings": []any{finding("high", "new.txt"), finding("low", "edit.txt")}}
	var first string
	for _, retry := range []bool{false, true} {
		raw, err := f.request(t, fields)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Task    string `json:"task_id"`
			ID      string `json:"review_result_id"`
			Verdict string `json:"verdict"`
			Replay  bool   `json:"idempotent"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || out.ID == "" || out.Task != f.taskID || out.Replay != retry || out.Verdict != "needs_revision" || retry && out.ID != first {
			t.Fatalf("unexpected reply %s %v", raw, err)
		}
		first = out.ID
	}
	fields["findings"] = []any{finding("low", "edit.txt"), finding("high", "new.txt")}
	if _, err := f.request(t, fields); !errors.Is(err, model.ErrConflict) && (!errors.As(err, &refusal) || refusal.Code != "CONFLICT") {
		t.Fatalf("expected conflict on changed finding order: %v", err)
	}
	f.count(t, 2)
}

func TestAttestTaskStaleOrAlteredEvidence(t *testing.T) {
	f := newTaskAttest(t)

	for _, mutate := range []func(*releasecode.TaskEvidence){
		func(e *releasecode.TaskEvidence) { e.Files = e.Files[:2]; e.Declared = e.Declared[:2] },
		func(e *releasecode.TaskEvidence) { e.Files[0].SHA256 = releasecode.Hash(nil) },
		func(e *releasecode.TaskEvidence) { e.Files[0].Bytes++ },
		func(e *releasecode.TaskEvidence) { e.Files[0].CompletedChecks = 0 },
		func(e *releasecode.TaskEvidence) { e.Request.Owner.Component = "wrong" },
		func(e *releasecode.TaskEvidence) { e.Request.TaskID = "different" },
		func(e *releasecode.TaskEvidence) { e.Request.PolicyDigest = "different" },
		func(e *releasecode.TaskEvidence) { e.Request.Repository = f.root },
		func(e *releasecode.TaskEvidence) { e.Base = e.Commit },
		func(e *releasecode.TaskEvidence) { e.Request.Version++ },
		func(e *releasecode.TaskEvidence) { e.Declared[0], e.Declared[1] = e.Declared[1], e.Declared[0] },
	} {
		e, err := releasecode.DecodeTaskEvidence(f.static.EvidenceJSON)
		if err != nil {
			t.Fatal(err)
		}
		mutate(&e)
		raw, _ := json.Marshal(e)
		row, err := f.store.CreateReviewResult(f.ctx, model.CreateReviewResult{TaskID: f.taskID, ReviewType: "code", Verdict: "approved", FindingsJSON: "[]", EvidenceJSON: string(raw)})
		if err != nil {
			t.Fatal(err)
		}
		cmd := f.cmd
		cmd.StaticReviewID = row.ID
		cmd.InputID = releasecode.Hash(raw)
		if _, err := f.submit(f.store, cmd); err == nil {
			t.Fatalf("accepted altered scope %s", raw)
		}
	}
	f.refuse(t, f.cmd, "stale_task_review", model.ErrConflict)

}
func TestAttestTaskRefusesMovedHead(t *testing.T) {
	f := newTaskAttest(t)
	runDocRegionsGit(t, f.root, "commit", "--allow-empty", "-qm", "same tree, different commit")
	f.refuse(t, f.cmd, "head_changed", model.ErrConflict)
	f.count(t, 1)
}
func TestAttestTaskReceiptBinding(t *testing.T) {
	for _, change := range []string{
		`DELETE FROM adhoc_effect_consumptions WHERE effect_kind='complete'`,
		`UPDATE adhoc_effect_consumptions SET claims_digest='different' WHERE effect_kind='complete'`,
		`UPDATE adhoc_effect_consumptions SET receipt=CAST(json_set(CAST(receipt AS TEXT),'$.actor_id','other') AS BLOB) WHERE effect_kind='complete'`,
	} {
		f := newTaskAttest(t)
		if _, err := f.store.(*sqlite.SQLiteStore).DB().ExecContext(f.ctx, change); err != nil {
			t.Fatal(err)
		}
		if _, err := f.submit(f.store, f.cmd); !errors.Is(err, model.ErrConflict) {
			t.Fatalf("expected refusal for %s: %v", change, err)
		}
		f.count(t, 1)
	}
}
