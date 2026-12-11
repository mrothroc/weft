package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/landqueue"
	"wefthq.dev/weft/internal/plugin"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

type landRegistryTransport struct {
	registry *pluginserver.Registry
}

func (tr *landRegistryTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	raw, err := tr.registry.HandleRequest(ctx, req.RequestID, req.Component, req.Method, req.Params)
	response := &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: raw}
	if err != nil && !errors.As(err, &response.Error) {
		response.Error = &transport.ProtocolError{Code: transport.ProtocolCodeInternalFallback, Message: err.Error()}
	}
	return response, nil
}

func (tr *landRegistryTransport) Listen(context.Context) <-chan plugin.Message { return nil }
func (tr *landRegistryTransport) Close() error                                 { return nil }

type landReviewTestResolver struct {
	engine landqueue.EngineEvidence
}

func (r landReviewTestResolver) Engine(context.Context, landqueue.Item) (landqueue.EngineEvidence, error) {
	return r.engine, nil
}

func landReviewRouter(t *testing.T, registry *pluginserver.Registry, components ...string) *plugin.ComponentRouter {
	t.Helper()
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	declared := make(map[string]*plugin.Component, len(components))
	active := make(map[string]bool, len(components))
	for _, component := range components {
		declared[component] = &plugin.Component{Enabled: true}
		active[component] = true
	}
	pm.InsertTestPlugin("weft-local", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "weft-local", Transport: "stdio",
			Components: plugin.NewComponentMap(declared)}, Source: plugin.SourceBundled},
		Transport: &landRegistryTransport{registry: registry}, State: plugin.StateActive, ActiveComps: active,
	})
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatal(err)
	}
	return plugin.NewPinnedComponentRouter(plugin.NewComponentRouter(pm), pm.ComponentBindings(components...), func(string) error { return nil })
}

func TestLandAdmissionRecordedReview(t *testing.T) {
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
	git("init", "-q", "-b", "main")
	if remotes := git("remote"); remotes != "" {
		t.Fatalf("expected a local-only repository, got remotes %q", remotes)
	}
	git("commit", "-q", "--allow-empty", "-m", "base")
	base := git("rev-parse", "HEAD")
	writeResult := func(content string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "change.go"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", "change.go")
		git("commit", "-qm", "result")
		return git("rev-parse", "HEAD")
	}
	old := writeResult("package old\n")
	reviewed := writeResult("package result\n")
	git("commit", "-q", "--allow-empty", "-m", "advance result head without changing the tree")
	head := git("rev-parse", "HEAD")
	common := filepath.Join(root, ".git")
	source := wire.GitLandSource{Repository: common, Ref: "refs/heads/main", BaseOID: base, HeadOID: head}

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
	ownerScope := wire.AdhocEffectScope{
		Audience: "weft-local", ProviderNamespace: "local:" + storeID, ProviderPartition: "local",
		StoreID: storeID, TaskRef: task.ID, SourceRoot: root, TaskLifetime: "fixture-task", TaskGeneration: "1",
	}
	client := landqueue.AdmissionClient{Router: landReviewRouter(t, registry, "gates", "storage"), Scope: scope}
	engine := landReviewTestResolver{engine: landqueue.EngineEvidence{
		Source: source, Reference: "confirmed-completion",
		Run: wire.LandRunEvidence{RunID: "run", Attempt: 1, ReceiptRef: "confirmed-completion", OwnerScope: &ownerScope, Actor: "author"},
	},
	}
	policy := landqueue.AdmissionPolicy{Resolver: engine, Review: client.Review}
	t.Run("writer-static", func(t *testing.T) {
		params, err := json.Marshal(map[string]string{"task_id": task.ID, "root": root, "base_ref": base, "guidance": "Review the full result"})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := registry.HandleRequest(t.Context(), "", "code", "review", params)
		if err != nil {
			t.Fatal(err)
		}
		var reply struct {
			ReviewID string `json:"review_result_id"`
		}
		if err := json.Unmarshal(raw, &reply); err != nil || reply.ReviewID == "" {
			t.Fatalf("expected a persisted task review, got %s (%v)", raw, err)
		}
		row, err := p.Store().GetReviewResult(t.Context(), reply.ReviewID)
		if err != nil {
			t.Fatal(err)
		}
		evidence, err := releasecode.DecodeTaskEvidence(row.EvidenceJSON)
		if err != nil || evidence.Actor != "evaluator/system" || evidence.Evaluator != "static" || evidence.Base != base ||
			evidence.Commit != head || evidence.Root != root || len(evidence.Files) != 1 || evidence.Files[0].Path != "change.go" ||
			evidence.Files[0].SHA256 != releasecode.Hash([]byte("package result\n")) {
			t.Fatalf("incorrect stored static review evidence %+v: %v", evidence, err)
		}
		if err := evidence.Validate(project.ID, ""); err != nil {
			t.Fatal(err)
		}
		item := landqueue.Item{Key: "writer-static", Run: &landqueue.RunReference{ID: "run", Attempt: 1}, ReviewRef: reply.ReviewID}
		_, failure := policy.Admit(t.Context(), item)
		if failure == nil || failure.Reason != landqueue.MissingReviewVerdict || failure.NextStep == "" {
			t.Fatalf("static review must refuse with a next step: %+v", failure)
		}
	})
	for _, tc := range []struct {
		name, verdict, base, head string
		mutate                    func(*releasecode.TaskEvidence)
		want                      landqueue.Reason
	}{
		{"approved-without-remotes", model.ReviewVerdictApproved, base, head, nil, ""},
		{"forged-storage-write", model.ReviewVerdictApproved, base, head, nil, landqueue.MissingReviewVerdict},
		{"needs-revision", model.ReviewVerdictNeedsRevision, base, head, nil, landqueue.ReviewNotApproved},
		{"no-review", "", "", "", nil, landqueue.MissingReviewVerdict},
		{"older-head", model.ReviewVerdictApproved, base, old, nil, landqueue.MissingReviewVerdict},
		{"older-head-identical-content", model.ReviewVerdictApproved, base, reviewed, nil, landqueue.MissingReviewVerdict},
		{"unavailable-review-root", model.ReviewVerdictApproved, base, head, func(e *releasecode.TaskEvidence) {
			e.Root = filepath.Join(root, "absent-review-worktree")
		}, landqueue.MissingReviewVerdict},
		{"missing-review-root", model.ReviewVerdictApproved, base, head, func(e *releasecode.TaskEvidence) {
			e.Root = ""
		}, landqueue.MissingReviewVerdict},
		{"rejected", model.ReviewVerdictRejected, base, head, nil, landqueue.ReviewNotApproved},
		{"fingerprint-only", model.ReviewVerdictApproved, base, head, nil, landqueue.MissingReviewVerdict},
		{"wrong-base", model.ReviewVerdictApproved, old, head, nil, landqueue.MissingReviewVerdict},
		{"self-review", model.ReviewVerdictApproved, base, head, func(e *releasecode.TaskEvidence) { e.Actor = "author" }, landqueue.MissingReviewVerdict},
		{"incomplete", model.ReviewVerdictApproved, base, head, func(e *releasecode.TaskEvidence) { e.Complete = false }, landqueue.MissingReviewVerdict},
		{"pending", model.ReviewVerdictEscalate, base, head, nil, landqueue.MissingReviewVerdict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := landqueue.Item{Key: tc.name, Run: &landqueue.RunReference{ID: "run", Attempt: 1},
				ReviewRef: "missing", OwnerInput: json.RawMessage(fmt.Sprintf(`{"task_id":%q}`, task.ID))}
			if tc.verdict != "" {
				evidence := fixtureIndependentReview(t, root, tc.base, tc.head, project.ID)
				if tc.mutate != nil {
					tc.mutate(&evidence)
				}
				create := fixtureReviewRow(t, task.ID, tc.verdict, evidence)
				if tc.name == "fingerprint-only" {
					create.EvidenceJSON = ""
				}
				if tc.name == "forged-storage-write" {
					params, err := json.Marshal(map[string]any{"entity": "review_results", "body": create})
					if err != nil {
						t.Fatal(err)
					}
					raw, writeErr := registry.HandleRequest(t.Context(), "", "storage", "create", params)
					if writeErr == nil {
						var row model.ReviewResult
						if err := json.Unmarshal(raw, &row); err != nil {
							t.Fatal(err)
						}
						item.ReviewRef = row.ID
					}
					admission, failure := policy.Admit(t.Context(), item)
					if writeErr == nil || failure == nil || failure.Reason != landqueue.MissingReviewVerdict {
						t.Fatalf("forged code evidence must be refused at storage and admission: write %v, admission %+v, failure %+v", writeErr, admission, failure)
					}
					return
				}
				row, err := p.Store().CreateReviewResult(t.Context(), create)
				if err != nil {
					t.Fatal(err)
				}
				item.ReviewRef = row.ID
			}
			admission, failure := policy.Admit(t.Context(), item)
			if tc.want == "" {
				if failure != nil || admission.Source != source || string(admission.OwnerInput) != string(item.OwnerInput) {
					t.Fatalf("expected admission for %s, got %+v, %+v", tc.name, admission, failure)
				}
				t.Run("gates-only-owner", func(t *testing.T) {
					client := landqueue.AdmissionClient{Router: landReviewRouter(t, registry, "gates"), Scope: scope}
					policy := landqueue.AdmissionPolicy{Resolver: engine, Review: client.Review}
					admission, failure := policy.Admit(t.Context(), item)
					if failure == nil || (failure.Reason != landqueue.MissingReviewVerdict && failure.Reason != landqueue.ProviderUnavailable) ||
						admission.Source != (wire.GitLandSource{}) {
						t.Fatalf("gates-only owner must refuse admission, got admission %+v and failure %+v", admission, failure)
					}
				})
				return
			}
			if failure == nil || failure.Reason != tc.want || failure.NextStep == "" {
				t.Fatalf("expected %s, got admission %+v and failure %+v", tc.want, admission, failure)
			}
			if (tc.name == "unavailable-review-root" || tc.name == "missing-review-root") &&
				!strings.Contains(failure.Detail, "reviewed repository identity is unavailable") {
				t.Fatalf("refusal omitted the unavailable repository identity: %+v", failure)
			}
		})
	}
}

func fixtureIndependentReview(t *testing.T, root, base, head, project string) releasecode.TaskEvidence {
	t.Helper()
	e, _, err := releasecode.BuildTaskEvidence(t.Context(), root, base, head, project, "fixture-review")
	if err != nil {
		t.Fatal(err)
	}
	e.Provider = releasecode.Provider{ID: "fixture-reviewer", Source: "installed", Evaluator: "independent", EvaluatorVersion: "1", PolicyVersion: "1"}
	e.Actor, e.Complete, e.Reason = "reviewer", true, "completed independent fixture review"
	for i := range e.Files {
		e.Files[i].ApplicableChecks, e.Files[i].CompletedChecks = 1, 1
	}
	return e
}

func fixtureReviewRow(t *testing.T, task, verdict string, e releasecode.TaskEvidence) model.CreateReviewResult {
	t.Helper()
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return model.CreateReviewResult{
		TaskID: task, ReviewType: model.ReviewTypeCode, Verdict: verdict,
		FindingsJSON: "[]", SourceSHA: e.Commit, EvidenceJSON: string(raw),
	}
}
