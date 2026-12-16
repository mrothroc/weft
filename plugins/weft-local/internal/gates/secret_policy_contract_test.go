package gates_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestSecretPolicyRecordedAndHistoricalGateAcceptance(t *testing.T) {
	ctx := context.Background()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	t.Setenv("GIT_AUTHOR_NAME", "Fixture")
	t.Setenv("GIT_AUTHOR_EMAIL", "fixture@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Fixture")
	t.Setenv("GIT_COMMITTER_EMAIL", "fixture@example.invalid")
	// A local self-upstream permits the gate's Git check without pushes or
	// writing Git configuration. These settings exist only in this test.
	t.Setenv("GIT_CONFIG_COUNT", "2")
	t.Setenv("GIT_CONFIG_KEY_0", "branch.main.remote")
	t.Setenv("GIT_CONFIG_VALUE_0", ".")
	t.Setenv("GIT_CONFIG_KEY_1", "branch.main.merge")
	t.Setenv("GIT_CONFIG_VALUE_1", "refs/heads/main")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("commit", "--allow-empty", "-m", "base")
	if err := os.WriteFile(filepath.Join(root, "review.txt"), []byte("Harmless text.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "review.txt")
	runGit("commit", "-m", "fixture")
	store, err := sqlite.New(filepath.Join(t.TempDir(), "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "release", Status: "in_progress", Labels: []string{"repo:" + filepath.Base(root)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, ReleaseID: release.ID, Title: "scope"}); err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	id := transport.PluginIdentity{PluginID: "weft-local", DiscoverySource: "bundled"}
	hostContext, err := json.Marshal(transport.RuntimeContext{
		Version:         transport.RuntimeContextVersion,
		Recipient:       id,
		ComponentOwners: map[string]transport.PluginIdentity{"gates": id},
		Capabilities: map[string][]transport.CapabilityProvider{
			"review:code": {{PluginIdentity: id, Component: "gates"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, err = transport.WithRequestRuntimeContext(ctx, hostContext)
	if err != nil {
		t.Fatal(err)
	}
	request := func(files string) (releasecode.EvidenceV2, error) {
		t.Helper()
		args, err := json.Marshal(map[string]any{"action": "review", "project_id": project.ID, "release_id": release.ID, "base_ref": "HEAD^", "code_files": files, "root": root, "guidance": "certify full fixture"})
		if err != nil {
			t.Fatal(err)
		}
		raw, callErr := p.HandleRequest(ctx, "code", args)
		var response struct {
			Evidence releasecode.EvidenceV2 `json:"evidence"`
		}
		if callErr == nil {
			if err := json.Unmarshal(raw, &response); err != nil {
				t.Fatal(err)
			}
		}
		return response.Evidence, callErr
	}
	latest := func() *model.ReviewResult {
		t.Helper()
		row, err := store.GetLatestReviewResult(ctx, release.ID, model.ReviewTypeCode)
		if err != nil || row == nil {
			t.Fatalf("latest review: %+v/%v", row, err)
		}
		return row
	}
	checkGate := func(wantPass bool) {
		t.Helper()
		row := latest()
		e, err := releasecode.DecodeReviewEvidence(row.EvidenceJSON)
		if err != nil {
			t.Fatal(err)
		}
		head, err := releasecode.Head(ctx, root)
		if err != nil {
			t.Fatal(err)
		}
		input := gates.ReleaseDeployInput{ReleaseID: release.ID, TaskCount: 1, CompletedTaskCount: 1,
			Resolution: gates.Resolution{Status: gates.ResolutionResolved, Roots: []string{root}},
			CodeReview: gates.CodeReviewEvidence{ActiveProvider: id, Required: true, ProjectID: project.ID, LatestVerdict: row.Verdict, LatestEvidenceJSON: row.EvidenceJSON, DeployRoot: root, DeployCommit: head}}
		attempts, err := store.LatestReleaseReviewAttempts(ctx, release.ID)
		if err != nil {
			t.Fatal(err)
		}
		input.CodeReview.HasAttempts = len(attempts) > 0
		input.CodeReview.Attempts = attempts
		input.CodeReview.ActiveProviderComponent = "gates"
		input.CodeReview.AttemptResults = map[string]*model.ReviewResult{row.ID: row}
		result, err := gates.NewReleaseShippedGate().Check(ctx, gate.StageOutput{Data: input})
		if err != nil || result.Passed != wantPass {
			t.Fatalf("policy %s gate passed=%t, want %t: %+v/%v", e.Adapter.Version, result.Passed, wantPass, result, err)
		}
		if !wantPass {
			if len(result.Violations) != 1 || result.Violations[0].Type != "code_review" {
				t.Fatalf("wrong refusal: %+v", result)
			}
		}
	}
	e, err := request(`["review.txt"]`)
	if err != nil {
		t.Fatal(err)
	}
	if e.Version != 2 || e.Adapter.Version != "1" || e.Adapter.ConfigSHA256 == "" {
		t.Fatalf("missing static policy provenance: %+v", e)
	}
	checkGate(true)
	if _, err := request(`["missing.txt"]`); err == nil {
		t.Fatal("missing file review passed")
	}
	checkGate(false)
}
