package runtimeexecutor

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

type mockSDLCStore struct {
	tasks         map[string]*model.Task
	projects      map[string]*model.Project
	releases      map[string]*model.Release
	designs       map[string]*model.Design
	deps          map[string][]model.TaskDependency
	reviewResults map[string][]model.ReviewResult
}

func (m *mockSDLCStore) GetTask(_ context.Context, id string) (*model.Task, error) {
	task, ok := m.tasks[id]
	if !ok {
		return nil, model.ErrNotFound
	}
	return task, nil
}

func (m *mockSDLCStore) GetProject(_ context.Context, id string) (*model.Project, error) {
	project, ok := m.projects[id]
	if !ok {
		return nil, model.ErrNotFound
	}
	return project, nil
}

func (m *mockSDLCStore) GetRelease(_ context.Context, id string) (*model.Release, error) {
	release, ok := m.releases[id]
	if !ok {
		return nil, model.ErrNotFound
	}
	return release, nil
}

func (m *mockSDLCStore) GetDesignByTaskID(_ context.Context, taskID string) (*model.Design, error) {
	design, ok := m.designs[taskID]
	if !ok {
		return nil, model.ErrNotFound
	}
	return design, nil
}

func (m *mockSDLCStore) ListTaskDependencies(_ context.Context, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	return append([]model.TaskDependency(nil), m.deps[filter.TaskID]...), nil
}

func (m *mockSDLCStore) ListReviewResults(_ context.Context, filter storage.ReviewResultFilter) ([]model.ReviewResult, error) {
	return append([]model.ReviewResult(nil), m.reviewResults[filter.TaskID]...), nil
}

type projectErrorStore struct {
	*mockSDLCStore
	err error
}

func (s *projectErrorStore) GetProject(context.Context, string) (*model.Project, error) {
	return nil, s.err
}

func TestSDLCHydrator_PopulatesNeutralExtra(t *testing.T) {
	const acceptanceCriteria = `**Behavioral:**
- go test ./... passes`

	store := &mockSDLCStore{
		tasks: map[string]*model.Task{
			"t1": {ID: "t1", Title: "Implement", Description: "desc", AcceptanceCriteria: acceptanceCriteria, Status: model.TaskStatusTodo, Priority: "high", ProjectID: "p1", ReleaseID: "r1"},
			"t2": {ID: "t2", Title: "Prereq", Status: model.TaskStatusCompleted},
		},
		projects: map[string]*model.Project{
			"p1": {ID: "p1", Name: "Project", Description: "project desc"},
		},
		releases: map[string]*model.Release{
			"r1": {ID: "r1", Name: "v1", Description: "release desc", Status: "planned"},
		},
		designs: map[string]*model.Design{
			"t1": {TaskID: "t1", Content: "design content"},
		},
		deps: map[string][]model.TaskDependency{
			"t1": {{TaskID: "t1", DependsOnTaskID: "t2"}},
		},
	}

	quest, err := (&SDLCHydrator{store: store}).Hydrate(context.Background(), map[string]any{
		"task_id": "t1",
		"root":    "/tmp/work",
	})
	if err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	if quest.Task.ID != "t1" || quest.Task.Title != "Implement" || quest.Task.Priority != "high" {
		t.Fatalf("task identity = %+v", quest.Task)
	}
	if quest.Context.Extra["root"] != "/tmp/work" {
		t.Fatalf("root extra = %v", quest.Context.Extra["root"])
	}
	if got := quest.Context.Extra[WeftLocalAcceptanceCriteriaKey]; got != acceptanceCriteria {
		t.Fatalf("acceptance extra = %v, want %q", got, acceptanceCriteria)
	}
	if got := quest.Context.Extra[WeftLocalProjectKey].(ProjectContext); got.Name != "Project" || got.Description != "project desc" {
		t.Fatalf("project context = %+v", got)
	}
	if got := quest.Context.Extra[WeftLocalReleaseKey].(ReleaseContext); got.Name != "v1" || got.Status != "planned" {
		t.Fatalf("release context = %+v", got)
	}
	if got := quest.Context.Extra[WeftLocalDesignKey].(DesignContext); got.Content != "design content" {
		t.Fatalf("design context = %+v", got)
	}
	deps := quest.Context.Extra[WeftLocalDependenciesKey].(Dependencies)
	if len(deps) != 1 || deps[0].Title != "Prereq" || deps[0].Status != string(model.TaskStatusCompleted) {
		t.Fatalf("dependencies = %+v", deps)
	}
	if got := quest.Context.Extra[WeftComplexitySignalKey]; got != 2 {
		t.Fatalf("complexity signal = %v, want 2", got)
	}

	wantSections := []string{"## Acceptance Criteria\n" + acceptanceCriteria}
	if !reflect.DeepEqual(quest.RenderedSections, wantSections) {
		t.Fatalf("RenderedSections = %#v, want %#v", quest.RenderedSections, wantSections)
	}
	if len(quest.Verification) != 1 {
		t.Fatalf("Verification count = %d, want 1", len(quest.Verification))
	}
	step := quest.Verification[0]
	if step.Command != "go test ./..." {
		t.Fatalf("Verification Command = %q, want %q", step.Command, "go test ./...")
	}
	if step.ExpectedExitCode != 0 {
		t.Fatalf("Verification ExpectedExitCode = %d, want 0", step.ExpectedExitCode)
	}
	if step.Timeout != "2m0s" {
		t.Fatalf("Verification Timeout = %q, want %q", step.Timeout, "2m0s")
	}
}

func TestSDLCHydrator_ProjectLookupNonSentinelNotFoundTextReturnsError(t *testing.T) {
	projectErr := errors.New("connection pool not found exhausted")
	store := &projectErrorStore{
		mockSDLCStore: &mockSDLCStore{
			tasks:    map[string]*model.Task{"t1": {ID: "t1", Status: model.TaskStatusTodo, ProjectID: "p1"}},
			projects: map[string]*model.Project{},
			releases: map[string]*model.Release{},
			designs:  map[string]*model.Design{},
			deps:     map[string][]model.TaskDependency{},
		},
		err: projectErr,
	}

	_, err := (&SDLCHydrator{store: store}).Hydrate(context.Background(), map[string]any{"task_id": "t1"})
	if !errors.Is(err, projectErr) {
		t.Fatalf("Hydrate() error = %v, want wrapped project error", err)
	}
}

func TestSDLCHydrator_ProjectLookupWrappedNotFoundIsTolerated(t *testing.T) {
	store := &projectErrorStore{
		mockSDLCStore: &mockSDLCStore{
			tasks:    map[string]*model.Task{"t1": {ID: "t1", Status: model.TaskStatusTodo, ProjectID: "p1"}},
			projects: map[string]*model.Project{},
			releases: map[string]*model.Release{},
			designs:  map[string]*model.Design{},
			deps:     map[string][]model.TaskDependency{},
		},
		err: fmt.Errorf("project p1: %w", model.ErrNotFound),
	}

	quest, err := (&SDLCHydrator{store: store}).Hydrate(context.Background(), map[string]any{"task_id": "t1"})
	if err != nil {
		t.Fatalf("Hydrate() error = %v", err)
	}
	if _, ok := quest.Context.Extra[WeftLocalProjectKey]; ok {
		t.Fatalf("project context present after wrapped ErrNotFound: %+v", quest.Context.Extra[WeftLocalProjectKey])
	}
}

func TestSDLCHydrator_EmptyAcceptanceCriteriaYieldsNoPromptOrVerification(t *testing.T) {
	store := &mockSDLCStore{
		tasks:    map[string]*model.Task{"t1": {ID: "t1", Status: model.TaskStatusTodo}},
		projects: map[string]*model.Project{},
		releases: map[string]*model.Release{},
		designs:  map[string]*model.Design{},
		deps:     map[string][]model.TaskDependency{},
	}

	quest, err := (&SDLCHydrator{store: store}).Hydrate(context.Background(), map[string]any{"task_id": "t1"})
	if err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	if quest.RenderedSections != nil {
		t.Fatalf("RenderedSections = %#v, want nil", quest.RenderedSections)
	}
	if quest.Verification != nil {
		t.Fatalf("Verification = %#v, want nil", quest.Verification)
	}
	if _, ok := quest.Context.Extra[WeftLocalAcceptanceCriteriaKey]; ok {
		t.Fatalf("acceptance extra present for empty criteria: %#v", quest.Context.Extra)
	}
}

// TestSDLCHydrator_HydrationRendersDesignReviewFeedback drives the real
// hydration path (NewHydrator -> Hydrate) and then the real prompt-render
// decision point (executor.RenderableExtra, which every adapter uses), so the
// reviewer's findings are proven to survive from storage into the prompt text
// an agent receives while revising after NEEDS_REVISION.
func TestSDLCHydrator_HydrationRendersDesignReviewFeedback(t *testing.T) {
	const feedbackMessage = "missing required section \"testing_strategy\""

	store := &mockSDLCStore{
		tasks:   map[string]*model.Task{"t1": {ID: "t1", Status: model.TaskStatusTodo}},
		designs: map[string]*model.Design{"t1": {TaskID: "t1", Content: "design content"}},
		reviewResults: map[string][]model.ReviewResult{
			"t1": {{
				ID:           "rr1",
				TaskID:       "t1",
				ReviewType:   model.ReviewTypeDesign,
				Verdict:      model.ReviewVerdictNeedsRevision,
				FindingsJSON: `[{"severity":"CRITICAL","category":"Completeness","message":"missing required section \"testing_strategy\"","recommendation":"Add a \"testing_strategy\" section to the design document"}]`,
			}},
		},
	}

	quest, err := NewHydrator(store).Hydrate(context.Background(), map[string]any{"task_id": "t1"})
	if err != nil {
		t.Fatalf("Hydrate: %v", err)
	}

	designCtx, ok := quest.Context.Extra[WeftLocalDesignKey].(DesignContext)
	if !ok {
		t.Fatalf("design context missing: %#v", quest.Context.Extra[WeftLocalDesignKey])
	}
	if designCtx.ReviewFeedback == "" {
		t.Fatal("DesignContext.ReviewFeedback is empty after hydration")
	}
	if !strings.Contains(designCtx.ReviewFeedback, feedbackMessage) {
		t.Fatalf("DesignContext.ReviewFeedback = %q, want it to carry %q", designCtx.ReviewFeedback, feedbackMessage)
	}

	rendered := strings.Join(executor.RenderableExtra(quest.Context.Extra), "\n")
	if !strings.Contains(rendered, "## Review Feedback") {
		t.Fatalf("rendered prompt missing Review Feedback section:\n%s", rendered)
	}
	if !strings.Contains(rendered, feedbackMessage) {
		t.Fatalf("rendered prompt missing feedback text %q:\n%s", feedbackMessage, rendered)
	}
}

func TestSDLCHydrator_ComplexitySignal(t *testing.T) {
	tests := []struct {
		name       string
		status     model.TaskStatus
		hasDesign  bool
		wantSignal int
	}{
		{name: "none", status: model.TaskStatusTodo, wantSignal: 0},
		{name: "design", status: model.TaskStatusTodo, hasDesign: true, wantSignal: 2},
		{name: "needs design", status: model.TaskStatusNeedsDesign, wantSignal: 1},
		{name: "design plus needs design", status: model.TaskStatusNeedsDesign, hasDesign: true, wantSignal: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &mockSDLCStore{
				tasks:    map[string]*model.Task{"t1": {ID: "t1", Status: tt.status}},
				projects: map[string]*model.Project{},
				releases: map[string]*model.Release{},
				designs:  map[string]*model.Design{},
				deps:     map[string][]model.TaskDependency{},
			}
			if tt.hasDesign {
				store.designs["t1"] = &model.Design{TaskID: "t1", Content: "design"}
			}
			quest, err := (&SDLCHydrator{store: store}).Hydrate(context.Background(), map[string]any{"task_id": "t1"})
			if err != nil {
				t.Fatalf("Hydrate: %v", err)
			}
			if got := quest.Context.Extra[WeftComplexitySignalKey]; got != tt.wantSignal {
				t.Fatalf("signal = %v, want %d", got, tt.wantSignal)
			}
		})
	}
}

func TestSDLCHydrator_AgentGuide(t *testing.T) {
	store := &mockSDLCStore{
		tasks:    map[string]*model.Task{"t1": {ID: "t1", Status: model.TaskStatusTodo}},
		projects: map[string]*model.Project{},
		releases: map[string]*model.Release{},
		designs:  map[string]*model.Design{},
		deps:     map[string][]model.TaskDependency{},
	}
	quest, err := (&SDLCHydrator{store: store}).Hydrate(context.Background(), map[string]any{"task_id": "t1"})
	if err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	if quest.AgentGuide != AgentGuide {
		t.Fatalf("AgentGuide = %q, want AgentGuide", quest.AgentGuide)
	}
	for _, want := range []string{
		"The task, its acceptance criteria and relevant project context are supplied",
		"above in this prompt",
		"Do not try to change the task's status yourself",
		"the worker runtime completes it\nafter gate evaluation",
	} {
		if !strings.Contains(quest.AgentGuide, want) {
			t.Errorf("AgentGuide missing %q: %s", want, quest.AgentGuide)
		}
	}
}

func TestSDLCHydrator_AgentGuideIndependentOfTaskProject(t *testing.T) {
	for _, id := range []string{"p1", ""} {
		t.Run("project="+id, func(t *testing.T) {
			// The guide uses supplied context regardless of optional project ownership.
			store := &mockSDLCStore{tasks: map[string]*model.Task{"t1": {ID: "t1", ProjectID: id}}}
			quest, err := (&SDLCHydrator{store: store}).Hydrate(t.Context(), map[string]any{"task_id": "t1"})
			if err != nil {
				t.Fatal(err)
			}
			if quest.AgentGuide != AgentGuide {
				t.Errorf("AgentGuide = %q, want AgentGuide", quest.AgentGuide)
			}
			if match := weftCommandPattern.FindString(quest.AgentGuide); match != "" {
				t.Errorf("AgentGuide advertises a command: %s", quest.AgentGuide)
			}
		})
	}
}
