package weftlocal_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/embeddedstorage"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

func TestReleaseShippedV2DefaultAndRequiredAttest(t *testing.T) {
	for _, path := range []string{"handler", "service"} {
		for _, policy := range []string{"default", "required", "optional-high"} {
			t.Run(path+"/"+policy, func(t *testing.T) {
				testReleaseDeploy(t, path, policy)
			})
		}
	}
}
func TestReleaseReviewScopesDeclaredFilesWithoutBase(t *testing.T) {
	testReleaseDeploy(t, "handler", "local")
}

func TestReleaseReviewScopesDeclaredFilesOnEmptyInterval(t *testing.T) {
	testReleaseDeploy(t, "service", "synced")
}

func testReleaseDeploy(t *testing.T, path, policy string) {
	p, store, root, project, release := scopedFixture(t)
	ctx := scopedReviewContext(t)
	t.Chdir(root)
	declared := policy == "local" || policy == "synced"
	if !declared {
		if _, err := store.CreateTask(t.Context(), model.CreateTask{ProjectID: project, ReleaseID: release, Title: "review task"}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().Exec("UPDATE tasks SET status='completed',completed_at=? WHERE release_id=?", timefmt.Format(time.Now()), release); err != nil {
			t.Fatal(err)
		}
	}
	files := `["review.txt"]`
	if policy == "required" {
		doc := `version: 1
reviewers:
  - {id: static, kind: static}
  - {id: attest, kind: attest}
required: [static, attest]
`
		if err := os.WriteFile(filepath.Join(root, reviewchain.PolicyPath), []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
		git(t, root, "add", reviewchain.PolicyPath)
		git(t, root, "commit", "-m", "require attest")
		files = `["review.txt","weft-review.yaml"]`
	}
	git(t, root, "branch", "fixture-upstream")
	track := func() { git(t, root, "branch", "--set-upstream-to=fixture-upstream") }
	if policy != "local" {
		track()
	}
	base := "HEAD^"
	if declared {
		base = ""
	}
	raw, err := reviewFromBase(t, p, root, project, release, files, base)
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Pending string `json:"pending_slot"`
		Input   string `json:"input_id"`
		Status  string `json:"status"`
		ID      string `json:"review_id"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	static, err := store.LatestReleaseReviewAttempt(ctx, release, "static")
	if err != nil || static == nil || static.ResultID != reply.ID || static.State != model.ReleaseReviewAttemptFinalized {
		t.Fatalf("static result: %+v %v", static, err)
	}
	if declared {
		var q reviewer.Request
		if err := json.Unmarshal(static.RequestJSON, &q); err != nil || q.BaseRef != q.HeadCommit || len(q.Roster.Files) != 1 || q.Roster.Files[0].Path != "review.txt" || q.Roster.Files[0].Status != "C" || q.Roster.TaskIDs == nil || len(q.Roster.TaskIDs) != 0 {
			t.Fatalf("declared scope: %+v %v", q, err)
		}
		if policy == "local" {
			track() // Deployment independently requires a synchronized upstream.
		}
	}
	a, err := store.LatestReleaseReviewAttempt(ctx, release, "attest")
	if err != nil {
		t.Fatal(err)
	}
	if policy == "required" {
		if reply.Pending != "attest" || reply.Status != "pending_attestation" || a == nil || a.State != model.ReleaseReviewAttemptBound || len(reply.Input) != 64 || a.InputDigest != reply.Input {
			t.Fatalf("missing pending attest input: %s", raw)
		}
	} else if a != nil || reply.Pending != "" || reply.Status != "approved" {
		t.Fatalf("unexpected optional attempt: %+v %s", a, raw)
	}
	deploy := func() error {
		if path == "handler" {
			tr := embeddedstorage.NewEmbeddedTransport()
			if err := embeddedstorage.RegisterBuiltinStorage(tr, store); err != nil {
				t.Fatal(err)
			}
			runtime, err := transport.RuntimeContextFromContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			stamp, _ := json.Marshal(runtime)
			_, err = tr.Send(ctx, &embeddedstorage.Request{Component: "storage", Type: embeddedstorage.TypeRequest, Method: "update", Params: json.RawMessage(`{"entity":"releases","id":"` + release + `","body":{"status":"deployed"}}`), RuntimeContext: stamp})
			return err
		}
		p.SetReleaseTransitionGate(func(ctx context.Context, id, from, to string, in service.ReleaseTransitionIntent) error {
			return embeddedstorage.RunReleaseTransitionGate(ctx, store, id, from, to, in)
		})
		p.SetReleaseDeferralUpdate(func(ctx context.Context, id string, u model.UpdateRelease, in service.ReleaseTransitionIntent) (*model.Release, error) {
			return embeddedstorage.UpdateReleaseWithDeferrals(ctx, store, id, u, in)
		})
		_, err := p.HandleRequest(ctx, "releases", json.RawMessage(`{"action":"update","release_id":"`+release+`","status":"deployed"}`))
		return err
	}
	check := func(reason string) {
		t.Helper()
		err := deploy()
		want := "deployed"
		if reason != "" {
			want = "in_progress"
			if err == nil || !strings.Contains(err.Error(), reason) {
				t.Fatalf("expected refusal %q, got %v", reason, err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		r, err := store.GetRelease(ctx, release)
		if err != nil || r.Status != want {
			t.Fatalf("expected status %s: %+v %v", want, r, err)
		}
	}
	if policy == "default" || declared {
		check("")
		return
	}
	findings := "[]"
	if policy == "required" {
		check("not finalized")
	} else {
		// Only the test opens the optional slot, using the real producer's scope.
		var q reviewer.Request
		if err := json.Unmarshal(static.RequestJSON, &q); err != nil {
			t.Fatal(err)
		}
		q.Reviewer.ID, q.Reviewer.TrustKind = "attest", "human"
		q.Reviewer.ConfigSHA256, err = reviewchain.AdapterDigest(reviewchain.DefaultPolicy().Reviewers[1])
		if err != nil {
			t.Fatal(err)
		}
		a, err = store.AdmitReleaseReviewAttempt(ctx, model.AdmitReleaseReviewAttempt{ReleaseID: release, ProjectID: project, Slot: "attest", OwnerPluginID: static.OwnerPluginID, OwnerSource: static.OwnerSource, OwnerComponent: static.OwnerComponent, AdapterVersion: "1", ConfigSHA256: q.Reviewer.ConfigSHA256, PolicySHA256: static.PolicySHA256})
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(q)
		reply.Input = releasecode.Hash(data)
		if _, err = store.BindReleaseReviewAttemptScope(ctx, a.AttemptID, data, reply.Input); err != nil {
			t.Fatal(err)
		}
		findings = `[{"severity":"HIGH","file":"review.txt","message":"unchecked boundary"}]`
	}
	params, _ := json.Marshal(map[string]any{"action": "attest", "project_id": project, "release_id": release, "input_id": reply.Input, "reviewer_id": "reader", "reviewer_kind": "human", "summary": "Checked changes", "disposition": "approved", "findings": json.RawMessage(findings)})
	if _, err := p.HandleRequest(ctx, "code", params); err != nil {
		t.Fatal(err)
	}
	if policy == "optional-high" {
		check("v2:attest:")
		return
	}
	check("")
}

func TestReleaseReviewReplaysStatic(t *testing.T) {
	p, store, root, project, release := scopedFixture(t)
	first := ""
	for range 2 {
		if _, err := scopedReview(t, p, root, project, release, "review.txt"); err != nil {
			t.Fatal(err)
		}
		row, err := store.GetLatestReviewResult(t.Context(), release, "code")
		if err != nil || row == nil {
			t.Fatal(err)
		}
		e, err := releasecode.DecodeReviewEvidence(row.EvidenceJSON)
		if err != nil || e.ReusedFrom != first || row.ID == first || len(e.Checks) == 0 {
			t.Fatalf("expected reuse of %q: %+v %v", first, e, err)
		}
		first = row.ID
	}
}

func TestReleaseReviewDerivesBaseFromUpstream(t *testing.T) {
	checkDerivedBase(t, true)
}

func TestReleaseReviewDerivesBaseFromOriginHead(t *testing.T) {
	checkDerivedBase(t, false)
}

func checkDerivedBase(t *testing.T, upstream bool) {
	t.Helper()
	p, store, root, project, release := scopedFixture(t)
	want, err := releasecode.Git(t.Context(), root, 256, "rev-parse", "HEAD^")
	if err != nil {
		t.Fatal(err)
	}
	if upstream {
		git(t, root, "branch", "target", "HEAD^")
		git(t, root, "branch", "--set-upstream-to=target")
		// Choosing origin instead would give an empty interval.
		git(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
	} else {
		// The remote tip differs from the merge-base.
		git(t, root, "checkout", "--detach", "HEAD^")
		git(t, root, "commit", "--allow-empty", "-m", "remote change")
		git(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
		git(t, root, "checkout", "main")
	}
	git(t, root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	if _, err := reviewFromBase(t, p, root, project, release, "review.txt", ""); err != nil {
		t.Fatal(err)
	}
	a, err := store.LatestReleaseReviewAttempt(t.Context(), release, "static")
	if err != nil || a == nil || a.State != model.ReleaseReviewAttemptFinalized {
		t.Fatalf("static attempt: %+v %v", a, err)
	}
	var q reviewer.Request
	if err := json.Unmarshal(a.RequestJSON, &q); err != nil || q.BaseRef != strings.TrimSpace(string(want)) {
		t.Fatalf("recorded base %q, want %s: %v", q.BaseRef, want, err)
	}
}
