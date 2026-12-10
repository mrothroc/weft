package embeddedstorage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func externalReviewFixture(t *testing.T) (*EmbeddedTransport, storage.Store, string, string, releasecode.Evidence, *plugin.ComponentRouter) {
	t.Helper()
	transport, store, project := newTestTransport(t)
	withCleanPushedGitCwd(t)
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("harmless committed text\n")
	if err := os.WriteFile(filepath.Join(root, "file.txt"), content, 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "file.txt"}, {"commit", "-m", "review fixture"}, {"push"}} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	release := createReleaseWithCompletedTasksForGate(t, transport, store, project, "external-provider")
	head, err := releasecode.Head(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	e := releasecode.Evidence{Version: 1, Provider: releasecode.Provider{ID: "external-provider", Source: "installed", Evaluator: "synthetic-external", EvaluatorVersion: "1", PolicyVersion: "1"}, ProjectID: project, ReleaseID: release, Complete: true, Root: root, Commit: head, Declared: []string{"file.txt"}, Files: []releasecode.File{{Path: "file.txt", Bytes: int64(len(content)), SHA256: releasecode.Hash(content), ApplicableChecks: 2, CompletedChecks: 2}}, Guidance: "full fixture"}
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Source: plugin.SourceBundled, Manifest: &plugin.Manifest{Name: "local-storage", Components: plugin.NewComponentMap(map[string]*plugin.Component{"storage": {Enabled: true}})}}, transport)
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatal(err)
	}
	return transport, store, project, release, e, plugin.NewComponentRouter(pm)
}
func providerStorageCall(t *testing.T, router *plugin.ComponentRouter, method string, e releasecode.Evidence) (*model.ReviewResult, error) {
	t.Helper()
	params, err := json.Marshal(map[string]any{"entity": "review_results", "body": map[string]any{"evidence": e, "verdict": "approved", "findings_json": "[]"}})
	if err != nil {
		t.Fatal(err)
	}
	response, err := router.RouteStorage(context.Background(), &plugin.Request{Type: plugin.TypeRequest, Component: "storage", Method: method, Params: params, RequestID: "provider-test"})
	if err != nil {
		return nil, err
	}
	if response.Error != nil {
		return nil, response.Error
	}
	var row model.ReviewResult
	if err := json.Unmarshal(response.Result, &row); err != nil {
		t.Fatal(err)
	}
	return &row, nil
}
func completeFromMarker(t *testing.T, marker *model.ReviewResult, terminal releasecode.Evidence) releasecode.Evidence {
	t.Helper()
	e, err := releasecode.Decode(marker.EvidenceJSON)
	if err != nil {
		t.Fatal(err)
	}
	terminal.AttemptID = e.AttemptID
	return terminal
}
func TestExternalProviderStorageAndGateContract(t *testing.T) {
	transport, store, _, release, e, router := externalReviewFixture(t)
	marker, err := providerStorageCall(t, router, "begin_release_code_review", e)
	if err != nil {
		t.Fatal(err)
	}
	e = completeFromMarker(t, marker, e)
	// Completion cannot substitute an identity; the recorder preserves admission provenance.
	e.ID = "replacement-at-completion"
	row, err := providerStorageCall(t, router, "complete_release_code_review", e)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := releasecode.Decode(row.EvidenceJSON)
	if err != nil || saved.ID != "external-provider" {
		t.Fatalf("admission provenance replaced: %+v/%v", saved, err)
	}
	evidence, err := buildReleaseDeployEvidence(context.Background(), store, release, service.ReleaseTransitionIntent{})
	if err != nil {
		t.Fatal(err)
	}
	gate, err := runReleaseShippedGate(context.Background(), evidence)
	if err != nil || !gate.Passed {
		t.Fatalf("external provider contract refused: %+v/%v", gate, err)
	}
	// Generic create cannot bypass the scoped protocol.
	pe := sendStorageErrAsProtocolError(t, transport, "create", plugin.EntityRequest{Entity: "review_results", Body: model.CreateReviewResult{ReleaseID: release, ReviewType: "code", Verdict: "approved", EvidenceJSON: row.EvidenceJSON}})
	if pe.Code != "INVALID_PARAMS" || !strings.Contains(pe.Message, "begin_release_code_review") {
		t.Fatalf("generic evidence bypass admitted: %+v", pe)
	}
}
func TestReleaseCodeMarkerFinalizeInterleaving(t *testing.T) {
	_, store, _, release, e, router := externalReviewFixture(t)
	svc := service.NewReleaseCodeReviewService(store)
	first, err := providerStorageCall(t, router, "begin_release_code_review", e)
	if err != nil {
		t.Fatal(err)
	}
	old := completeFromMarker(t, first, e)
	newer, err := providerStorageCall(t, router, "begin_release_code_review", e)
	if err != nil {
		t.Fatal(err)
	}
	current := completeFromMarker(t, newer, e)
	var wg sync.WaitGroup
	wg.Add(2)
	oldErr := make(chan error, 1)
	newErr := make(chan error, 1)
	go func() {
		defer wg.Done()
		_, err := svc.CompleteReleaseCodeReview(context.Background(), old, "approved", "[]", "")
		oldErr <- err
	}()
	go func() {
		defer wg.Done()
		_, err := svc.CompleteReleaseCodeReview(context.Background(), current, "approved", "[]", "")
		newErr <- err
	}()
	wg.Wait()
	if err := <-oldErr; err == nil || !strings.Contains(err.Error(), "superseded") {
		t.Fatalf("older marker finalized: %v", err)
	}
	if err := <-newErr; err != nil {
		t.Fatal(err)
	}
	latest, err := store.GetLatestReviewResult(context.Background(), release, "code")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := releasecode.Decode(latest.EvidenceJSON)
	if err != nil || saved.AttemptID != current.AttemptID || !saved.Complete {
		t.Fatalf("wrong current terminal: %+v/%v", saved, err)
	}
	// A later incomplete attempt supersedes even a valid approval at the same commit.
	if _, err := providerStorageCall(t, router, "begin_release_code_review", e); err != nil {
		t.Fatal(err)
	}
	evidence, err := buildReleaseDeployEvidence(context.Background(), store, release, service.ReleaseTransitionIntent{})
	if err != nil {
		t.Fatal(err)
	}
	gate, err := runReleaseShippedGate(context.Background(), evidence)
	if err != nil || gate.Passed || len(gate.Violations) != 1 || gate.Violations[0].Type != "code_review" {
		t.Fatalf("older approval survived incomplete marker: %+v/%v", gate, err)
	}
}

func recordApprovedFixture(t *testing.T, store storage.Store, releaseID, sourceSHA string) {
	t.Helper()
	ctx := context.Background()
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("committed review fixture\n")
	file := filepath.Join(root, "contract-fixture.txt")
	if _, err := os.Stat(file); os.IsNotExist(err) {
		if err := os.WriteFile(file, content, 0600); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"add", "contract-fixture.txt"}, {"commit", "-m", "contract fixture"}, {"push"}} {
			cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git: %v %s", err, out)
			}
		}
	}
	release, err := store.GetRelease(ctx, releaseID)
	if err != nil {
		t.Fatal(err)
	}
	head, err := releasecode.Head(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	e := releasecode.Evidence{Version: 1, Provider: releasecode.Provider{ID: "fixture-provider", Source: "installed", Evaluator: "synthetic", EvaluatorVersion: "1", PolicyVersion: "1"}, ProjectID: release.ProjectID, ReleaseID: releaseID, Declared: []string{"contract-fixture.txt"}, Root: root, Commit: head, Complete: true, Files: []releasecode.File{{Path: "contract-fixture.txt", SHA256: releasecode.Hash(content), Bytes: int64(len(content)), ApplicableChecks: 1, CompletedChecks: 1}}}
	svc := service.NewReleaseCodeReviewService(store)
	marker, err := svc.BeginReleaseCodeReview(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	e = completeFromMarker(t, marker, e)
	if _, err := svc.CompleteReleaseCodeReview(ctx, e, "approved", "[]", sourceSHA); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseCodePublicationRefusesInvalidEvidence(t *testing.T) {
	_, store, project, release, template, router := externalReviewFixture(t)
	for _, tc := range []struct {
		name   string
		mutate func(*releasecode.Evidence)
	}{
		{"unknown_version", func(e *releasecode.Evidence) { e.Version = 2 }},
		{"incomplete", func(e *releasecode.Evidence) { e.Complete = false }},
		{"replacement_roster", func(e *releasecode.Evidence) { e.Declared = []string{"other.txt"} }},
		{"partial_checks", func(e *releasecode.Evidence) { e.Files[0].CompletedChecks = 0 }},
		{"commit_blob", func(e *releasecode.Evidence) { e.Files[0].SHA256 = strings.Repeat("c", 64) }},
		{"wrong_commit", func(e *releasecode.Evidence) { e.Commit = strings.Repeat("d", 40) }},
		{"root", func(e *releasecode.Evidence) { e.Root = "relative" }},
		{"wrong_scope", func(e *releasecode.Evidence) { e.ProjectID = "different" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := template
			e.Files = append([]releasecode.File(nil), template.Files...)
			marker, err := providerStorageCall(t, router, "begin_release_code_review", e)
			if err != nil {
				t.Fatal(err)
			}
			e = completeFromMarker(t, marker, e)
			tc.mutate(&e)
			if _, err := providerStorageCall(t, router, "complete_release_code_review", e); err == nil {
				t.Fatalf("invalid %s publication approved", tc.name)
			}
			latest, err := store.GetLatestReviewResult(context.Background(), release, "code")
			if err != nil || latest.ID != marker.ID || latest.Verdict != "escalate" {
				t.Fatalf("invalid publication replaced refusal marker: %+v/%v", latest, err)
			}
		})
	}
	other, err := store.CreateProject(context.Background(), model.CreateProject{Name: "other"})
	if err != nil {
		t.Fatal(err)
	}
	bad := template
	bad.ProjectID = other.ID
	if _, err := providerStorageCall(t, router, "begin_release_code_review", bad); err == nil {
		t.Fatal("cross-project admission allowed")
	}
	bad = template
	bad.ID = ""
	if _, err := providerStorageCall(t, router, "begin_release_code_review", bad); err == nil {
		t.Fatal("missing provider provenance admitted")
	}
	if project == "" {
		t.Fatal("fixture missing project")
	}
}

// Publication re-resolves the target: if the release lost its repo: label after
// admission and carries only a scope: work area, the terminal write is refused
// with the add-repo remedy and the refusal marker stays latest.
func TestReleaseCodePublicationRefusesScopeOnlyRelease(t *testing.T) {
	_, store, _, release, e, router := externalReviewFixture(t)
	marker, err := providerStorageCall(t, router, "begin_release_code_review", e)
	if err != nil {
		t.Fatal(err)
	}
	scopeOnly := []string{"scope:" + filepath.Base(e.Root)}
	if _, err := store.UpdateRelease(context.Background(), release, model.UpdateRelease{Labels: &scopeOnly}); err != nil {
		t.Fatal(err)
	}
	if _, err := providerStorageCall(t, router, "complete_release_code_review", completeFromMarker(t, marker, e)); err == nil || !strings.Contains(err.Error(), "add a `repo:<name>` label") {
		t.Fatalf("scope-only publication = %v, want the add-repo refusal", err)
	}
	latest, err := store.GetLatestReviewResult(context.Background(), release, "code")
	if err != nil || latest.ID != marker.ID {
		t.Fatalf("scope-only publication replaced the marker: %+v/%v", latest, err)
	}
}

type failingReviewStore struct{ storage.Store }

func (s failingReviewStore) CreateReviewResult(ctx context.Context, p model.CreateReviewResult) (*model.ReviewResult, error) {
	if p.Verdict != "escalate" {
		return nil, fmt.Errorf("injected terminal write failure")
	}
	return s.Store.CreateReviewResult(ctx, p)
}
func (s failingReviewStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.Store.WithTx(ctx, func(tx storage.Store) error { return fn(failingReviewStore{tx}) })
}
func TestReleaseCodeFinalWriteFailureRetainsMarker(t *testing.T) {
	_, store, _, release, e, router := externalReviewFixture(t)
	marker, err := providerStorageCall(t, router, "begin_release_code_review", e)
	if err != nil {
		t.Fatal(err)
	}
	e = completeFromMarker(t, marker, e)
	_, err = service.NewReleaseCodeReviewService(failingReviewStore{store}).CompleteReleaseCodeReview(context.Background(), e, "approved", "[]", "")
	if err == nil || !strings.Contains(err.Error(), "injected terminal write failure") {
		t.Fatalf("terminal write failure ignored: %v", err)
	}
	latest, err := store.GetLatestReviewResult(context.Background(), release, "code")
	if err != nil || latest.ID != marker.ID {
		t.Fatalf("failed finalization changed marker: %+v/%v", latest, err)
	}
}

type failingSnapshotStore struct{ storage.Store }

func (s failingSnapshotStore) UpdateRelease(ctx context.Context, id string, p model.UpdateRelease) (*model.Release, error) {
	if p.SourceSHA != nil {
		return nil, fmt.Errorf("injected snapshot write failure")
	}
	return s.Store.UpdateRelease(ctx, id, p)
}
func (s failingSnapshotStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.Store.WithTx(ctx, func(tx storage.Store) error { return fn(failingSnapshotStore{tx}) })
}
func TestReleaseCodeSnapshotFailureRollsBackTerminal(t *testing.T) {
	_, store, _, release, e, router := externalReviewFixture(t)
	marker, err := providerStorageCall(t, router, "begin_release_code_review", e)
	if err != nil {
		t.Fatal(err)
	}
	e = completeFromMarker(t, marker, e)
	row, err := service.NewReleaseCodeReviewService(failingSnapshotStore{store}).CompleteReleaseCodeReview(context.Background(), e, "approved", "[]", strings.Repeat("a", 64))
	if err == nil || !strings.Contains(err.Error(), "snapshot write failure") || row != nil {
		t.Fatalf("snapshot failure must return no rolled-back row: %+v/%v", row, err)
	}
	latest, err := store.GetLatestReviewResult(context.Background(), release, "code")
	if err != nil || latest.ID != marker.ID {
		t.Fatalf("terminal append survived rollback: %+v/%v", latest, err)
	}
	status := "planned"
	if _, err := store.UpdateRelease(context.Background(), release, model.UpdateRelease{Status: &status}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.NewReleaseCodeReviewService(store).CompleteReleaseCodeReview(context.Background(), e, "approved", "[]", ""); err == nil {
		t.Fatal("scope state changed during evaluation but publication passed")
	}
}

type failingAdmissionBoundaryStore struct{ storage.Store }

func (s failingAdmissionBoundaryStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.Store.WithTx(ctx, func(tx storage.Store) error {
		if err := fn(tx); err != nil {
			return err
		}
		return fmt.Errorf("injected post-insert admission failure")
	})
}
func TestReleaseCodeAdmissionFailureReturnsNilRow(t *testing.T) {
	_, store, _, release, e, _ := externalReviewFixture(t)
	row, err := service.NewReleaseCodeReviewService(failingAdmissionBoundaryStore{store}).BeginReleaseCodeReview(context.Background(), e)
	if err == nil || !strings.Contains(err.Error(), "post-insert admission failure") || row != nil {
		t.Fatalf("failed admission must return no rolled-back row: %+v/%v", row, err)
	}
	latest, err := store.GetLatestReviewResult(context.Background(), release, "code")
	if err != nil || latest != nil {
		t.Fatalf("failed admission survived rollback: %+v/%v", latest, err)
	}
}
