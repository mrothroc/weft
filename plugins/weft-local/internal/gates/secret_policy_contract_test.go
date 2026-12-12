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
	"wefthq.dev/weft/plugins/weft-local/internal/service"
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
	request := func(files string) (releasecode.Evidence, error) {
		t.Helper()
		args, err := json.Marshal(map[string]any{"action": "review", "project_id": project.ID, "release_id": release.ID, "code_files": files, "root": root, "guidance": "certify full fixture"})
		if err != nil {
			t.Fatal(err)
		}
		raw, callErr := p.HandleRequest(ctx, "code", args)
		var response struct {
			Evidence releasecode.Evidence `json:"evidence"`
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
		e, err := releasecode.Decode(row.EvidenceJSON)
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
		result, err := gates.NewReleaseShippedGate().Check(ctx, gate.StageOutput{Data: input})
		if err != nil || result.Passed != wantPass {
			t.Fatalf("policy %s gate passed=%t, want %t: %+v/%v", e.PolicyVersion, result.Passed, wantPass, result, err)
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
	if e.PolicyVersion != "2" {
		t.Errorf("response PolicyVersion = %q, want 2", e.PolicyVersion)
	}
	saved, err := releasecode.Decode(latest().EvidenceJSON)
	if err != nil {
		t.Fatal(err)
	}
	if saved.PolicyVersion != "2" {
		t.Errorf("stored PolicyVersion = %q, want 2", saved.PolicyVersion)
	}
	if saved.Version != 1 || saved.EvaluatorVersion != "1" {
		t.Fatalf("schema/evaluator changed: %+v", saved.Provider)
	}
	// Publish real service rows under each historical policy; the consumer
	// accepts each row's provenance, rather than today's producer version.
	svc := service.NewReleaseCodeReviewService(store)
	for _, version := range []string{"1", "2"} {
		e.PolicyVersion = version
		marker, err := svc.BeginReleaseCodeReview(ctx, e)
		if err != nil {
			t.Fatal(err)
		}
		admitted, err := releasecode.Decode(marker.EvidenceJSON)
		if err != nil {
			t.Fatal(err)
		}
		e.AttemptID = admitted.AttemptID
		if _, err := svc.CompleteReleaseCodeReview(ctx, e, "approved", "[]", ""); err != nil {
			t.Fatal(err)
		}
		checkGate(true)
		t.Logf("PolicyVersion %s complete row accepted", version)
	}
	previous := latest().ID
	if _, err := request(`["missing.txt"]`); err == nil {
		t.Fatal("missing file review passed")
	}
	row := latest()
	saved, err = releasecode.Decode(row.EvidenceJSON)
	if err != nil {
		t.Fatal(err)
	}
	if row.ID == previous || saved.Complete || saved.PolicyVersion != "2" {
		t.Errorf("new incomplete marker did not supersede approval under policy 2: id=%s complete=%t policy=%s", row.ID, saved.Complete, saved.PolicyVersion)
	}
	checkGate(false)
}
