package weftlocal_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func scopedFixture(t *testing.T) (*weftlocal.Plugin, *sqlite.SQLiteStore, string, string, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	git(t, root, "init", "-b", "main")
	git(t, root, "config", "user.name", "Fixture")
	git(t, root, "config", "user.email", "fixture@example.invalid")
	git(t, root, "commit", "--allow-empty", "-m", "base")
	if err := os.WriteFile(filepath.Join(root, "review.txt"), []byte("Harmless text.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, root, "add", "review.txt")
	git(t, root, "commit", "-m", "fixture")
	store, err := sqlite.New(filepath.Join(t.TempDir(), "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.CreateProject(context.Background(), model.CreateProject{Name: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(context.Background(), model.CreateRelease{ProjectID: project.ID, Name: "release", Status: "in_progress", Labels: []string{"repo:" + filepath.Base(root)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, ReleaseID: release.ID, Title: "review task"}); err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p, store, root, project.ID, release.ID
}
func scopedReview(t *testing.T, p *weftlocal.Plugin, root, project, release, files string) (json.RawMessage, error) {
	t.Helper()
	return reviewFromBase(t, p, root, project, release, files, "HEAD^")
}
func reviewFromBase(t *testing.T, p *weftlocal.Plugin, root, project, release, files, base string) (json.RawMessage, error) {
	params := map[string]any{"action": "review", "project_id": project, "release_id": release, "code_files": files, "root": root, "guidance": "certify full fixture"}
	if base != "" {
		params["base_ref"] = base
	}
	args, _ := json.Marshal(params)
	return p.HandleRequest(scopedReviewContext(t), "code", args)
}

func scopedReviewContext(t *testing.T) context.Context {
	t.Helper()
	ctx, err := transport.WithRequestRuntimeContext(t.Context(), json.RawMessage(`{
		"version":1,
		"recipient":{"plugin_id":"weft-local","discovery_source":"project"},
		"component_owners":{"gates":{"plugin_id":"weft-local","discovery_source":"project"}},
		"capabilities":{"review:code":[{"plugin_id":"weft-local","discovery_source":"project","component":"gates"}]}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}
func TestScopedCodeReviewCompleteAndFailureSupersedesApproval(t *testing.T) {
	p, store, root, project, release := scopedFixture(t)
	raw, err := scopedReview(t, p, root, project, release, `["review.txt"]`)
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Status   string                 `json:"status"`
		Evidence releasecode.EvidenceV2 `json:"evidence"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "approved" || !resp.Evidence.Complete || resp.Evidence.Owner.PluginID != "weft-local" || resp.Evidence.Owner.DiscoverySource != "project" || !resp.Evidence.Coverage.Structural {
		t.Fatalf("complete review not approved/auditable: %s", raw)
	}
	if err := resp.Evidence.Validate(project, release, releasecode.DispositionStructural); err != nil {
		t.Fatal(err)
	}
	latest, err := store.GetLatestReviewResult(context.Background(), release, "code")
	if err != nil || latest.Verdict != releasecode.DispositionStructural || latest.TaskID != "" {
		t.Fatalf("approved taskless row missing: %+v/%v", latest, err)
	}
	if _, err := scopedReview(t, p, root, project, release, `["missing.txt"]`); err == nil {
		t.Fatal("missing file review passed")
	}
	latestAttempt, err := store.LatestReleaseReviewAttempt(t.Context(), release, "static")
	if err != nil || latestAttempt == nil || latestAttempt.State != model.ReleaseReviewAttemptAdmitted || latestAttempt.ResultID != "" {
		t.Fatalf("failed admission did not supersede approval: %+v/%v", latestAttempt, err)
	}
}
func TestScopedCodeReviewInabilityAndBlockers(t *testing.T) {
	for _, tc := range []struct {
		name, content, filename, files string
		wantError                      bool
		wantStatus                     string
	}{
		{"parse", "package broken {", "bad.go", `["bad.go"]`, true, ""},
		{"binary", "binary\x00data", "bad.txt", `["bad.txt"]`, true, ""},
		{"blank_roster", "harmless", "bad.txt", `["bad.txt", ""]`, true, ""},
		{"duplicate", "harmless", "bad.txt", `["bad.txt", "bad.txt"]`, true, ""},
		{"malformed_json", "harmless", "bad.txt", `["bad.txt"`, true, ""},
		{"critical", "password = \"hardcoded123\"", "bad.txt", `["bad.txt"]`, false, "needs_revision"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, store, root, project, release := scopedFixture(t)
			if err := os.WriteFile(filepath.Join(root, tc.filename), []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"add", tc.filename}, {"commit", "-m", "case"}} {
				git(t, root, args...)
			}
			raw, err := scopedReview(t, p, root, project, release, tc.files)
			if tc.wantError {
				if err == nil {
					t.Fatalf("incomplete %s evaluation passed: %s", tc.name, raw)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(raw), tc.wantStatus) {
					t.Fatalf("blocker approved: %s", raw)
				}
			}
			latest, err := store.LatestReleaseReviewAttempt(t.Context(), release, "static")
			if err != nil || latest == nil {
				t.Fatalf("no attempt: %v", err)
			}
			if latest.ResultID == "" && tc.wantError {
				return
			}
			row, err := store.GetReviewResult(t.Context(), latest.ResultID)
			if err != nil || row == nil || row.Verdict != releasecode.DispositionUnable && row.Verdict != releasecode.DispositionNeedsRevision {
				t.Fatalf("inability/blocker stored approval: %+v/%v", latest, err)
			}
		})
	}
}

func TestScopedCodeReviewDirtyBudgetAndChangedScope(t *testing.T) {
	p, store, root, project, release := scopedFixture(t)
	if err := os.WriteFile(filepath.Join(root, "untracked.txt"), []byte("untracked"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := scopedReview(t, p, root, project, release, `["review.txt"]`); err == nil {
		t.Fatal("dirty tree certified")
	}
	if err := os.Remove(filepath.Join(root, "untracked.txt")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_REVIEW_MAX_BYTES", "1")
	if _, err := scopedReview(t, p, root, project, release, `["review.txt"]`); err == nil {
		t.Fatal("budget-truncated review certified")
	}
	t.Setenv("WEFT_REVIEW_MAX_BYTES", "1000")
	status := "planned"
	if _, err := store.UpdateRelease(context.Background(), release, model.UpdateRelease{Status: &status}); err != nil {
		t.Fatal(err)
	}
	if _, err := scopedReview(t, p, root, project, release, `["review.txt"]`); err == nil {
		t.Fatal("inactive release scope certified")
	}
}

// Review start refuses a release whose only label is a scope: work area, even
// one equal to the checkout's basename, and names the add-repo remedy.
func TestReleaseCodeReviewStartRefusesScopeOnlyRelease(t *testing.T) {
	p, store, root, project, release := scopedFixture(t)
	scopeOnly := []string{"scope:" + filepath.Base(root)}
	if _, err := store.UpdateRelease(context.Background(), release, model.UpdateRelease{Labels: &scopeOnly}); err != nil {
		t.Fatal(err)
	}
	response, err := scopedReview(t, p, root, project, release, `["review.txt"]`)
	var pe *weftlocal.ProtocolError
	if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" || !strings.Contains(pe.Message, "add a `repo:<name>` label") {
		t.Fatalf("scope-only review start = %s / %v, want the add-repo refusal", response, err)
	}
}

func TestScopedCodeReviewLosingRecipientCannotSupersedeApproval(t *testing.T) {
	p, store, root, project, release := scopedFixture(t)
	if _, err := scopedReview(t, p, root, project, release, `["review.txt"]`); err != nil {
		t.Fatal(err)
	}
	before, err := store.GetLatestReviewResult(t.Context(), release, "code")
	if err != nil || before == nil || before.Verdict != releasecode.DispositionStructural {
		t.Fatalf("expected approval, got %+v, %v", before, err)
	}
	ctx, err := transport.WithRequestRuntimeContext(t.Context(), json.RawMessage(`{
		"version":1,
		"recipient":{"plugin_id":"weft-local","discovery_source":"bundled"},
		"component_owners":{"review":{"plugin_id":"other","discovery_source":"project"}},
		"capabilities":{"review:code":[{"plugin_id":"other","discovery_source":"project","component":"review"}]}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	args, err := json.Marshal(map[string]string{"action": "review", "project_id": project, "release_id": release, "code_files": `["review.txt"]`, "root": root, "guidance": "certify full fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.HandleRequest(ctx, "code", args); err == nil || !strings.Contains(err.Error(), "active review:code provider") {
		t.Fatalf("expected active provider refusal, got %v", err)
	}
	after, err := store.GetLatestReviewResult(t.Context(), release, "code")
	if err != nil || after == nil || after.ID != before.ID {
		t.Fatalf("losing evaluator replaced approval: %+v, %v", after, err)
	}
}

func TestReleaseReviewRefusesWhenNoBaseDerivable(t *testing.T) {
	p, _, root, project, release := scopedFixture(t)
	_, err := reviewFromBase(t, p, root, project, release, "review.txt", "")
	pe := requireProtocolCode(t, err, "INVALID_PARAMS")
	if !strings.Contains(pe.Message, "no base could be derived") || !strings.Contains(pe.Message, "pass --base-ref") {
		t.Fatalf("missing base recovery guidance: %s", pe.Message)
	}
}
