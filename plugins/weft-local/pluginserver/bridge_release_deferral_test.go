package pluginserver

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestStdioReleaseUpdateAuditedDeferral(t *testing.T) {
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	content := []byte("release fixture\n")
	if err := os.WriteFile("review.txt", content, 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "--initial-branch=main"},
		{"config", "user.name", "Test User"}, {"config", "user.email", "test@example.test"},
		{"add", "review.txt"}, {"commit", "-m", "review fixture"}, {"branch", "fixture-upstream"}, {"branch", "--set-upstream-to=fixture-upstream"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	dbRoot := t.TempDir()
	dbPath := filepath.Join(dbRoot, "store.db")
	p, err := weftlocal.New(dbPath, weftlocal.WithProjectRoot(dbRoot))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	registry := NewRegistry()
	if _, err := RegisterStorageHandlers(registry, p); err != nil {
		t.Fatal(err)
	}
	RegisterPluginHandlers(registry, p)
	store := p.Store()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "project"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "release", Status: "in_progress", Labels: []string{"repo:" + filepath.Base(root)}})
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "follow-up", AcceptanceCriteria: "Add TestDeferredBehavior."})
	if err != nil {
		t.Fatal(err)
	}
	head, err := releasecode.Head(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	e := releasecode.Evidence{
		Version: releasecode.Version, Provider: releasecode.Provider{ID: "fixture", Source: "installed", Evaluator: "test", EvaluatorVersion: "1", PolicyVersion: "1"},
		ProjectID: project.ID, ReleaseID: release.ID, Root: root, Commit: head, Complete: true,
		Declared: []string{"review.txt"}, Files: []releasecode.File{{Path: "review.txt", Bytes: int64(len(content)), SHA256: releasecode.Hash(content), ApplicableChecks: 1, CompletedChecks: 1}},
	}
	reviewer := service.NewReleaseCodeReviewService(store)
	marker, err := reviewer.BeginReleaseCodeReview(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	admitted, err := releasecode.Decode(marker.EvidenceJSON)
	if err != nil {
		t.Fatal(err)
	}
	e.AttemptID = admitted.AttemptID
	_, err = reviewer.CompleteReleaseCodeReview(ctx, e, "needs_revision", `[{"severity":"HIGH","category":"Testing","message":"Add a regression check"}]`, "")
	if err != nil {
		t.Fatal(err)
	}

	id := transport.PluginIdentity{PluginID: e.ID, DiscoverySource: e.Source}
	runtimeContext, err := json.Marshal(transport.RuntimeContext{
		Version:         transport.RuntimeContextVersion,
		Recipient:       id,
		ComponentOwners: map[string]transport.PluginIdentity{"sample": id},
		Capabilities: map[string][]transport.CapabilityProvider{
			"review:code": {{PluginIdentity: id, Component: "sample"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, err = transport.WithRequestRuntimeContext(ctx, runtimeContext)
	if err != nil {
		t.Fatal(err)
	}
	request := map[string]any{"release_id": release.ID, "status": "deployed"}
	call := func() error {
		t.Helper()
		raw, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		_, err = registry.HandleRequest(ctx, "test-update", "releases", "update", raw)
		return err
	}
	err = call()
	if err == nil {
		t.Fatal("deploy unexpectedly passed without the deferral")
	}
	ref := regexp.MustCompile(`v1:[^ :]+:1:[a-f0-9]{64}`).FindString(err.Error())
	if ref == "" {
		t.Fatalf("deploy refusal has no finding reference: %v", err)
	}
	request["code_review_deferrals"] = []map[string]string{{"finding": ref, "task_id": task.ID, "named_test": "TestDeferredBehavior", "reason": "Follow-up is tracked"}}
	if err := call(); err == nil || !strings.Contains(err.Error(), "nonblank operator") {
		t.Fatalf("tool accepted missing operator: %v", err)
	}
	request["operator"] = "operator"
	if err := call(); err != nil {
		t.Fatalf("tool deploy refused: %v", err)
	}
	reopened, err := sqlite.New(dbPath, dbRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	stored, err := reopened.GetRelease(ctx, release.ID)
	if err != nil || stored.Status != "deployed" {
		t.Fatalf("release after reopen: %+v, %v", stored, err)
	}
	var linked string
	if err := reopened.DB().QueryRow(`SELECT task_id FROM release_code_review_deferrals WHERE release_id=?`, release.ID).Scan(&linked); err != nil || linked != task.ID {
		t.Fatalf("audit task = %q, %v", linked, err)
	}
}
