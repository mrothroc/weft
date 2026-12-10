package weftlocal

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/sdlc-contract/plangate"
)

type planEdgeFailureStore struct {
	storage.Store
	dependencyReads      int
	releaseDependencyErr error
}

func (s *planEdgeFailureStore) WithReadTx(ctx context.Context, fn func(storage.Store) error) error {
	return storage.ReadTx(ctx, s.Store, func(tx storage.Store) error {
		return fn(planEdgeFailureReads{Store: tx, owner: s})
	})
}

func (s *planEdgeFailureStore) WithOptimisticTx(ctx context.Context, fn func(storage.Store) error) error {
	return storage.OptimisticTx(ctx, s.Store, fn)
}

type planEdgeFailureReads struct {
	storage.Store
	owner *planEdgeFailureStore
}

func (s planEdgeFailureReads) ListTaskDependencies(ctx context.Context, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	s.owner.dependencyReads++
	if s.owner.releaseDependencyErr != nil {
		return s.Store.ListTaskDependencies(ctx, filter)
	}
	id := filter.TaskIDs[0]
	return []model.TaskDependency{{TaskID: id, DependsOnTaskID: id}}, io.ErrUnexpectedEOF
}

func (s planEdgeFailureReads) ListReleaseDependencies(ctx context.Context, filter storage.ReleaseDependencyFilter) ([]model.ReleaseDependency, error) {
	if s.owner.releaseDependencyErr != nil {
		return nil, s.owner.releaseDependencyErr
	}
	return s.Store.ListReleaseDependencies(ctx, filter)
}

func TestReleaseReviewReportsUnavailableDependencyGraph(t *testing.T) {
	root := t.TempDir()
	raw, err := sqlite.New(filepath.Join(root, "plan.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	store := &planEdgeFailureStore{Store: raw}
	plugin, err := New("", WithProjectRoot(root), WithStore(store))
	if err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plugin.Close() })
	ctx := t.Context()
	project, err := raw.CreateProject(ctx, model.CreateProject{Name: "plan review"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := raw.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "plan", Status: "planned"})
	if err != nil {
		t.Fatal(err)
	}
	for _, description := range []string{"Work", "[[plan-role: capstone]] [[plan-role: integration]]"} {
		if _, err := raw.CreateTask(ctx, model.CreateTask{
			ProjectID: project.ID, ReleaseID: release.ID, Title: "Implementation", Description: description,
			AcceptanceCriteria: "Verified", EstimatedHours: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}

	params, err := json.Marshal(map[string]string{"action": "review", "release_id": release.ID})
	if err != nil {
		t.Fatal(err)
	}
	response, err := plugin.HandleRequest(ctx, "releases", params)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Passed      bool                     `json:"passed"`
		Disposition string                   `json:"disposition"`
		Findings    []review.Finding         `json:"findings"`
		Checks      []review.StructuralCheck `json:"check_results"`
		TaskScores  []taskScoreRow           `json:"task_scores"`
	}
	if err := json.Unmarshal(response, &result); err != nil {
		t.Fatal(err)
	}
	if !result.Passed || result.Disposition != review.DispositionApproved || len(result.TaskScores) != 2 || store.dependencyReads != 1 {
		t.Fatalf("unavailable graph interfered with the readable plan: %s", response)
	}
	found := false
	for _, check := range result.Checks {
		if check.Name == "plan-seams" {
			found = !check.Completed && check.Error != ""
		}
	}
	if !found {
		t.Errorf("missing incomplete seam check: %s", response)
	}

	count := 0
	for _, finding := range result.Findings {
		if finding.RuleID == "" {
			continue
		}
		count++
		if finding.RuleID != string(plangate.RuleGraphUnavailable) || finding.Source != "deterministic" ||
			finding.Severity != "INFO" || finding.Message != "dependency graph unavailable" {
			t.Errorf("unexpected seam finding %+v", finding)
		}
	}
	if count != 1 {
		t.Errorf("want one seam advisory: %s", response)
	}
}

func TestReleaseReviewReportsUnavailableCrossReleaseEvidence(t *testing.T) {
	root := t.TempDir()
	raw, err := sqlite.New(filepath.Join(root, "plan.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	store := &planEdgeFailureStore{Store: raw, releaseDependencyErr: io.ErrUnexpectedEOF}
	plugin, err := New("", WithProjectRoot(root), WithStore(store))
	if err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plugin.Close() })
	ctx := t.Context()
	project, err := raw.CreateProject(ctx, model.CreateProject{Name: "plan review"})
	if err != nil {
		t.Fatal(err)
	}
	var release *model.Release
	var taskIDs []string
	for _, name := range []string{"reviewed plan", "other plan"} {
		release, err = raw.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		task, err := raw.CreateTask(ctx, model.CreateTask{
			ProjectID: project.ID, ReleaseID: release.ID, Title: "Work", Description: "Implement it",
			AcceptanceCriteria: "Verified", EstimatedHours: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		taskIDs = append(taskIDs, task.ID)
	}
	if _, err := raw.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: taskIDs[1], DependsOnTaskID: taskIDs[0]}); err != nil {
		t.Fatal(err)
	}
	params, err := json.Marshal(map[string]string{"action": "review", "release_id": release.ID})
	if err != nil {
		t.Fatal(err)
	}
	response, err := plugin.HandleRequest(ctx, "releases", params)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Passed      bool                     `json:"passed"`
		Disposition string                   `json:"disposition"`
		Findings    []review.Finding         `json:"findings"`
		Checks      []review.StructuralCheck `json:"check_results"`
	}
	if err := json.Unmarshal(response, &result); err != nil {
		t.Fatal(err)
	}
	if !result.Passed || result.Disposition != review.DispositionApproved || len(result.Checks) != 4 {
		t.Fatalf("unavailable cross-release evidence interfered with readable checks: %s", response)
	}
	incomplete := 0
	for _, check := range result.Checks {
		if !check.Completed {
			incomplete++
			if check.Name != "plan-seams" || check.Error == "" {
				t.Errorf("unexpected incomplete check: %+v", check)
			}
		}
	}
	count := 0
	for _, finding := range result.Findings {
		if finding.RuleID != "" {
			count++
			if finding.RuleID != string(plangate.RuleCrossReleaseUnavailable) || finding.Source != "deterministic" ||
				finding.Severity != "INFO" || finding.ActionClass != "" || finding.RecommendationText() == "" {
				t.Errorf("unexpected seam finding %+v", finding)
			}
		}
	}
	if count != 1 || incomplete != 1 {
		t.Errorf("expected one unavailable seam advisory and incomplete check: %s", response)
	}
}
