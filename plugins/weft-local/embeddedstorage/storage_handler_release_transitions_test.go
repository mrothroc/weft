package embeddedstorage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	coregate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	taskservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/sdlc-contract/plangate"
)

type planSnapshotStore struct {
	storage.Store
	rootEdgeReader                                      storage.TaskDependencyStore
	t                                                   *testing.T
	path                                                string
	transactions                                        int
	reads                                               []string
	depFilters                                          []storage.TaskDependencyFilter
	afterRoster                                         func()
	roster                                              []model.Task
	partial                                             []model.TaskDependency
	releaseErr, rosterErr, edgeErr, beginErr, finishErr error
	beforeEdges                                         func()
	rootEvidenceReader                                  storage.Store
	releaseReads                                        []string
	taskReads                                           []string
	releaseDepFilters                                   []storage.ReleaseDependencyFilter
	taskMemberships                                     map[string]string
	releaseDeps                                         []model.ReleaseDependency
	taskReadErr                                         error
	labelReadErr                                        error
	labelErrorID                                        string
	releaseDepErr                                       error
	beforeMembership                                    func()
}

func (s *planSnapshotStore) WithReadTx(ctx context.Context, fn func(storage.Store) error) error {
	s.transactions++
	if s.beginErr != nil {
		return s.beginErr
	}
	err := storage.ReadTx(ctx, s.Store, func(tx storage.Store) error {
		return fn(planSnapshotReads{Store: tx, owner: s})
	})
	if err != nil {
		return err
	}
	return s.finishErr
}

func (s *planSnapshotStore) WithOptimisticTx(ctx context.Context, fn func(storage.Store) error) error {
	return storage.OptimisticTx(ctx, s.Store, fn)
}

func (s *planSnapshotStore) GetRelease(ctx context.Context, id string) (*model.Release, error) {
	s.t.Error("release read escaped the snapshot callback")
	return s.Store.GetRelease(ctx, id)
}

func (s *planSnapshotStore) ListTasks(ctx context.Context, filter storage.TaskFilter) ([]model.Task, error) {
	s.t.Error("roster read escaped the snapshot callback")
	return s.Store.ListTasks(ctx, filter)
}

func (s *planSnapshotStore) ListTaskDependencies(ctx context.Context, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	s.t.Error("dependency read escaped the snapshot callback")
	if s.rootEdgeReader != nil {
		return s.rootEdgeReader.ListTaskDependencies(ctx, filter)
	}
	return nil, errors.New("dependency read requires the snapshot callback")
}

func (s *planSnapshotStore) GetTask(ctx context.Context, id string) (*model.Task, error) {
	s.t.Error("membership read escaped the snapshot callback")
	return s.rootEvidenceReader.GetTask(ctx, id)
}

func (s *planSnapshotStore) ListReleaseDependencies(ctx context.Context, filter storage.ReleaseDependencyFilter) ([]model.ReleaseDependency, error) {
	s.t.Error("release dependency read escaped the snapshot callback")
	return s.rootEvidenceReader.ListReleaseDependencies(ctx, filter)
}

type planSnapshotReads struct {
	storage.Store
	owner *planSnapshotStore
}

func (s planSnapshotReads) GetRelease(ctx context.Context, id string) (*model.Release, error) {
	s.owner.reads = append(s.owner.reads, "release")
	s.owner.releaseReads = append(s.owner.releaseReads, id)
	if s.owner.labelReadErr != nil && id == s.owner.labelErrorID {
		return nil, s.owner.labelReadErr
	}
	if s.owner.releaseErr != nil {
		return nil, s.owner.releaseErr
	}
	return s.Store.GetRelease(ctx, id)
}

func (s planSnapshotReads) ListTasks(ctx context.Context, filter storage.TaskFilter) ([]model.Task, error) {
	s.owner.reads = append(s.owner.reads, "roster")
	if s.owner.rosterErr != nil {
		return s.owner.roster, s.owner.rosterErr
	}
	if s.owner.roster != nil {
		return s.owner.roster, nil
	}
	tasks, err := s.Store.ListTasks(ctx, filter)
	if err == nil && s.owner.afterRoster != nil {
		s.owner.afterRoster()
	}
	return tasks, err
}

func (s planSnapshotReads) ListTaskDependencies(ctx context.Context, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	s.owner.reads = append(s.owner.reads, "edges")
	s.owner.depFilters = append(s.owner.depFilters, filter)
	if s.owner.beforeEdges != nil {
		s.owner.beforeEdges()
	}
	if s.owner.edgeErr != nil {
		return s.owner.partial, s.owner.edgeErr
	}
	return s.Store.ListTaskDependencies(ctx, filter)
}

func (s planSnapshotReads) GetTask(ctx context.Context, id string) (*model.Task, error) {
	s.owner.taskReads = append(s.owner.taskReads, id)
	if s.owner.beforeMembership != nil {
		s.owner.beforeMembership()
	}
	task, err := s.Store.GetTask(ctx, id)
	if task != nil {
		s.owner.taskMemberships[id] = task.ReleaseID
	}
	if s.owner.taskReadErr != nil {
		return task, s.owner.taskReadErr
	}
	return task, err
}

func (s planSnapshotReads) ListReleaseDependencies(ctx context.Context, filter storage.ReleaseDependencyFilter) ([]model.ReleaseDependency, error) {
	s.owner.releaseDepFilters = append(s.owner.releaseDepFilters, filter)
	dependencies, err := s.Store.ListReleaseDependencies(ctx, filter)
	s.owner.releaseDeps = dependencies
	if s.owner.releaseDepErr != nil {
		return dependencies, s.owner.releaseDepErr
	}
	return dependencies, err
}

func newPlanSnapshotStore(t *testing.T) (*planSnapshotStore, string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "plan.db")
	raw, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	project, err := raw.CreateProject(t.Context(), model.CreateProject{Name: "plan-review"})
	if err != nil {
		t.Fatal(err)
	}
	return &planSnapshotStore{
		Store: raw, rootEvidenceReader: raw, t: t, path: path,
		taskMemberships: make(map[string]string),
	}, project.ID
}

func createSeamFixture(t *testing.T, store storage.Store, projectID string, blocked bool) (string, []string) {
	t.Helper()
	ctx := t.Context()
	release, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: projectID, Name: "plan", Status: "planned"})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, title := range []string{"Prerequisite", "Follow-up", "Final verification"} {
		description, ac := "Implement the task", "Verify the result"
		switch len(ids) {
		case 0:
			if blocked {
				ac = ""
			}
		case 1:
			description = "[[requires: " + ids[0] + "]]"
		case 2:
			ac += "\n[[plan-role: capstone]]"
		}
		task, err := store.CreateTask(ctx, model.CreateTask{
			ProjectID: projectID, ReleaseID: release.ID, Title: title, Description: description,
			AcceptanceCriteria: ac, EstimatedHours: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, task.ID)
	}
	return release.ID, ids
}

func createSeamEdges(t *testing.T, store storage.Store, ids []string) string {
	t.Helper()
	edge, err := store.CreateTaskDependency(t.Context(), model.CreateTaskDependency{TaskID: ids[1], DependsOnTaskID: ids[0]})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTaskDependency(t.Context(), model.CreateTaskDependency{TaskID: ids[2], DependsOnTaskID: ids[1]}); err != nil {
		t.Fatal(err)
	}
	return edge.ID
}

func TestBuildPlanReviewEvidenceBatchesDependencyLookup(t *testing.T) {
	store, projectID := newPlanSnapshotStore(t)
	releaseID, ids := createSeamFixture(t, store.Store, projectID, false)
	firstEdge := createSeamEdges(t, store.Store, ids)
	input, result := evaluateSeamFixture(t, store, releaseID)
	if store.transactions != 1 || !slices.Equal(store.reads, []string{"release", "roster", "edges"}) ||
		len(store.depFilters) != 1 || !slices.Equal(slices.Sorted(slices.Values(store.depFilters[0].TaskIDs)), slices.Sorted(slices.Values(ids))) {
		t.Fatalf("snapshot transactions=%d reads=%v filters=%+v", store.transactions, store.reads, store.depFilters)
	}
	wantEdges := map[string][]string{ids[1]: {ids[0]}, ids[2]: {ids[1]}}
	if got := taskDependsOnByID(input.Tasks); !reflect.DeepEqual(got, wantEdges) {
		t.Fatalf("immediate dependency snapshot = %v, want %v", got, wantEdges)
	}
	if !result.Passed || len(seamViolations(t, result)) != 0 {
		t.Fatalf("freshly connected plan = %+v", result)
	}

	if err := store.DeleteTaskDependency(t.Context(), firstEdge); err != nil {
		t.Fatal(err)
	}
	_, result = evaluateSeamFixture(t, store, releaseID)
	wantSubjects := map[plangate.RuleID][]string{
		plangate.RuleUntrackedPrerequisite: {ids[1], ids[0]},
		plangate.RuleCapstoneOrphan:        {ids[2], ids[0]},
	}
	findings := seamViolations(t, result)
	if !result.Passed || len(findings) != len(wantSubjects) {
		t.Fatalf("disconnected plan = %+v", result)
	}
	for rule, subjects := range wantSubjects {
		finding := findings[rule]
		if finding.TaskID != subjects[0] || !strings.Contains(finding.Message, subjects[1]) {
			t.Errorf("%s finding = %+v, want primary %s and target %s", rule, finding, subjects[0], subjects[1])
		}
	}
}

func TestPlanReviewReadsOneCommittedSnapshot(t *testing.T) {
	store, project := newPlanSnapshotStore(t)
	releaseID, ids := createSeamFixture(t, store.Store, project, false)
	firstEdge := createSeamEdges(t, store.Store, ids)
	writer, err := sqlite.New(store.path, filepath.Dir(store.path), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	// Give the root-read mutant a separate connection from the snapshot.
	store.rootEdgeReader = writer
	store.afterRoster = func() {
		// Commit a new roster and edge set after the reader has the old roster.
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		err := writer.WithTx(ctx, func(tx storage.Store) error {
			if err := tx.DeleteTaskDependency(ctx, firstEdge); err != nil {
				return err
			}
			task, err := tx.GetTask(ctx, ids[0])
			if err != nil {
				return err
			}
			_, err = tx.UpdateTask(ctx, task.ID, model.UpdateTaskData{ReleaseID: new(""), ExpectedUpdatedAt: &task.UpdatedAt})
			return err
		})
		if err != nil {
			t.Fatalf("committing the competing plan: %v", err)
		}
	}
	before, result := evaluateSeamFixture(t, store, releaseID)
	if len(before.Tasks) != 3 || !slices.Equal(taskDependsOnByID(before.Tasks)[ids[1]], []string{ids[0]}) ||
		len(seamViolations(t, result)) != 0 || before.DependencyLookupFailed {
		t.Fatalf("mixed snapshot: roster=%v edges=%v", before.Tasks, taskDependsOnByID(before.Tasks))
	}
	store.afterRoster = nil
	after, result := evaluateSeamFixture(t, store, releaseID)
	findings := seamViolations(t, result)
	if len(after.Tasks) != 2 || len(taskDependsOnByID(after.Tasks)[ids[1]]) != 0 ||
		!slices.Equal(taskDependsOnByID(after.Tasks)[ids[2]], []string{ids[1]}) ||
		len(findings) != 1 || findings[plangate.RuleExternalPrerequisiteUntracked].TaskID != ids[1] || after.DependencyLookupFailed {
		t.Fatalf("next review missed committed change: roster=%v edges=%v", after.Tasks, taskDependsOnByID(after.Tasks))
	}
}

func TestPlanReviewReadsCommittedIntegrationEdges(t *testing.T) {
	store, project := newPlanSnapshotStore(t)
	releaseID := createCrossRelease(t, store.Store, project, "integration plan")
	integration := createCrossPlanTask(t, store.Store, project, releaseID, "[[plan-role: integration]]", "Verified")
	first := createCrossPlanTask(t, store.Store, project, releaseID, "First component", "Verified")
	second := createCrossPlanTask(t, store.Store, project, releaseID, "Second component", "Verified")
	createCrossPlanTaskEdge(t, store.Store, integration, first)

	_, result := evaluateSeamFixture(t, store, releaseID)
	seams := seamViolations(t, result)
	if finding := seams[plangate.RuleIntegrationUnwired]; !result.Passed || len(seams) != 1 ||
		finding.TaskID != integration || finding.Message != "Integration task "+integration+" is missing a direct dependency link for "+second+"." {
		t.Fatalf("partially wired plan = %+v", result)
	}

	createCrossPlanTaskEdge(t, store.Store, second, integration)
	input, result := evaluateSeamFixture(t, store, releaseID)
	wantEdges := map[string][]string{integration: {first}, second: {integration}}
	if got := taskDependsOnByID(input.Tasks); input.DependencyLookupFailed || !reflect.DeepEqual(got, wantEdges) {
		t.Fatalf("immediate dependency snapshot = %v, want %v", got, wantEdges)
	}
	if !result.Passed || len(seamViolations(t, result)) != 0 {
		t.Fatalf("connected plan = %+v", result)
	}

	store.partial = []model.TaskDependency{{TaskID: integration, DependsOnTaskID: first}}
	store.edgeErr = io.ErrUnexpectedEOF
	input, result = evaluateSeamFixture(t, store, releaseID)
	if !input.DependencyLookupFailed || len(input.Tasks) != 3 || len(taskDependsOnByID(input.Tasks)) != 0 {
		t.Fatalf("failed edge read produced unexpected evidence: %+v", input)
	}
	seams = seamViolations(t, result)
	if !result.Passed || len(seams) != 1 || seams[plangate.RuleGraphUnavailable].Message != "dependency graph unavailable" {
		t.Fatalf("failed edge read gate result = %+v", result)
	}
}

func TestBuildPlanReviewEvidenceSkipsDependencyLookupWhenNoTasks(t *testing.T) {
	store, projectID := newPlanSnapshotStore(t)
	release, err := store.CreateRelease(t.Context(), model.CreateRelease{ProjectID: projectID, Name: "empty", Status: "planned"})
	if err != nil {
		t.Fatal(err)
	}
	input, result := evaluateSeamFixture(t, store, release.ID)
	if store.transactions != 1 || len(store.depFilters) != 0 || len(store.releaseDepFilters) != 0 ||
		len(store.taskReads) != 0 || !slices.Equal(store.releaseReads, []string{release.ID}) ||
		len(input.Tasks) != 0 || input.DependencyLookupFailed {
		t.Fatalf("empty roster used unexpected evidence: %+v, reads %v", input, store.reads)
	}
	if result.Passed || len(result.Violations) != 1 || result.Violations[0].Description != "release plan has no tasks" {
		t.Fatalf("empty release verdict = %+v", result)
	}
}

func TestBuildReleaseTransitionEvidenceDependencyFailure(t *testing.T) {
	for _, tc := range []struct {
		name             string
		err              error
		partial, blocked bool
	}{
		{name: "deadline while request is live", err: context.DeadlineExceeded},
		{name: "transient I/O", err: io.ErrUnexpectedEOF},
		{name: "permanent lookup", err: errors.New("invalid dependency filter")},
		{name: "partial I/O with blocker", err: io.ErrUnexpectedEOF, partial: true, blocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, project := newPlanSnapshotStore(t)
			releaseID, ids := createSeamFixture(t, store.Store, project, tc.blocked)
			store.edgeErr = tc.err
			if tc.partial {
				store.partial = []model.TaskDependency{{TaskID: ids[1], DependsOnTaskID: ids[0]}}
			}
			input, result := evaluateSeamFixture(t, store, releaseID)
			if len(input.Tasks) != 3 || !input.DependencyLookupFailed || len(taskDependsOnByID(input.Tasks)) != 0 ||
				len(store.depFilters) != 1 || len(store.depFilters[0].TaskIDs) != 3 {
				t.Fatalf("failed edge read produced unexpected evidence: %+v", input)
			}
			findings := seamViolations(t, result)
			unavailable := findings[plangate.RuleGraphUnavailable]
			if result.Passed == tc.blocked || len(findings) != 1 || unavailable.Message != "dependency graph unavailable" ||
				!strings.Contains(unavailable.RecommendationText(), "Retry") || strings.Contains(unavailable.Message, tc.err.Error()) {
				t.Fatalf("failed edge read gate result = %+v", result)
			}
		})
	}
}

func TestPlanSnapshotFailsWithoutReliableRoster(t *testing.T) {
	for _, stage := range []string{"release", "roster", "unsupported", "begin", "finalize", "cancel during edge read"} {
		t.Run(stage, func(t *testing.T) {
			store, project := newPlanSnapshotStore(t)
			releaseID, ids := createSeamFixture(t, store.Store, project, false)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			failure := errors.New("injected snapshot failure")
			want := failure
			var owner storage.Store = store
			switch stage {
			case "release":
				store.releaseErr = failure
			case "roster":
				store.rosterErr = failure
				store.roster = []model.Task{{ID: ids[0]}}
			case "unsupported":
				owner = struct{ storage.Store }{Store: store.Store}
				want = model.ErrServiceUnavailable
			case "begin":
				store.beginErr = failure
			case "finalize":
				store.finishErr = failure
			case "cancel during edge read":
				store.beforeEdges = cancel
				store.edgeErr = io.ErrUnexpectedEOF
				store.partial = []model.TaskDependency{{TaskID: ids[1], DependsOnTaskID: ids[0]}}
				want = context.Canceled
			}
			input, roster, err := plan.LoadPlanInput(ctx, owner, releaseID)
			if !errors.Is(err, want) || len(input.Tasks) != 0 || roster != nil {
				t.Fatalf("loader returned input=%+v roster=%v err=%v, want %v and no evidence", input, roster, err, want)
			}
		})
	}
}

func TestPlanReviewEffortAdvisoryProjection(t *testing.T) {
	input := plan.PlanInput{
		Release: model.Release{ID: "r", Status: "planned"},
		Tasks: []plan.PlanTask{{
			ID: "1", Title: "Planned work", Status: "todo", Priority: plan.PriorityHigh,
			Description: "Implement the task", AcceptanceCriteria: "Verify the result",
			WSJFFactors: &model.WSJFFactors{UserValue: 3, TimeCriticality: 3, RiskReduction: 3, JobSize: 3},
		}},
	}
	result, err := runPlanReviewGate(t.Context(), coregate.StageOutput{Data: input})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Passed || len(result.Violations) != 1 || len(result.Annotations) != 1 {
		t.Fatalf("plan transition result = %+v, want a pass with one annotated advisory", result)
	}
	const message = "1 of 1 plannable tasks have no effort estimate"
	ruleID := string(plangate.RuleEffortEstimateMissing)
	if violation := result.Violations[0]; violation.Type != ruleID || violation.Severity != "INFO" || violation.Description != message {
		t.Errorf("violation = %+v, want %s INFO with description %q", violation, ruleID, message)
	}
	finding, ok := result.Annotations[0].(review.Finding)
	if !ok || finding.RuleID != ruleID || finding.Source != "deterministic" || finding.Severity != "INFO" ||
		finding.Category != "Work Breakdown" || finding.Message != message || finding.ActionClass != "" {
		t.Errorf("annotation = %+v, want the deterministic effort advisory", result.Annotations[0])
	}
}

func TestReleaseUpdateSeamFindingsAreAdvisory(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("blocked=%t", blocked), func(t *testing.T) {
			store, project := newPlanSnapshotStore(t)
			releaseID, ids := createSeamFixture(t, store.Store, project, blocked)
			other := createCrossRelease(t, store.Store, project, "prerequisite")
			target := createCrossPlanTask(t, store.Store, project, other, "Other work", "Verified")
			createCrossPlanTaskEdge(t, store.Store, ids[1], target)
			source, err := store.Store.GetTask(t.Context(), ids[1])
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.UpdateTask(t.Context(), source.ID, model.UpdateTaskData{
				Description: new(source.Description + "\nBacklog"), ExpectedUpdatedAt: &source.UpdatedAt,
			}); err != nil {
				t.Fatal(err)
			}
			_, result := evaluateSeamFixture(t, store, releaseID)
			findings := seamViolations(t, result)
			wantSubjects := map[plangate.RuleID]string{
				plangate.RuleUntrackedPrerequisite:         ids[0],
				plangate.RuleCrossReleaseDependencyMissing: target,
				plangate.RuleStaleMembershipText:           "Backlog",
			}
			if len(findings) != 5 || result.Passed == blocked {
				t.Fatalf("plan transition result = %+v", result)
			}
			for rule, subject := range wantSubjects {
				if got := findings[rule]; got.TaskID != ids[1] || !strings.Contains(got.Message, subject) {
					t.Errorf("%s finding = %+v, want primary %s and subject %s", rule, got, ids[1], subject)
				}
			}

			var log bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			request, err := json.Marshal(map[string]any{
				"entity": "releases", "id": releaseID, "body": map[string]string{"status": "in_progress"},
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = handleUpdateRelease(store.Store)(t.Context(), request)
			current, getErr := store.Store.GetRelease(t.Context(), releaseID)
			if getErr != nil {
				t.Fatal(getErr)
			}
			if blocked {
				var protocol *ProtocolError
				if !errors.As(err, &protocol) || protocol.Code != "GATE_BLOCKED" || current.Status != "planned" {
					t.Fatalf("blocked transition err=%v status=%s", err, current.Status)
				}
				for rule := range wantSubjects {
					if !strings.Contains(protocol.Message, string(rule)+" source=deterministic") {
						t.Errorf("blocked transition omitted %s: %v", rule, protocol)
					}
				}
				return
			}
			if err != nil || current.Status != "in_progress" {
				t.Fatalf("advisory blocked release transition: err=%v status=%s", err, current.Status)
			}
			seen := make(map[string]bool)
			decoder := json.NewDecoder(&log)
			for decoder.More() {
				var record map[string]any
				if err := decoder.Decode(&record); err != nil {
					t.Fatal(err)
				}
				if id, ok := record["rule_id"].(string); ok && record["source"] == "deterministic" && record["release_id"] == releaseID {
					seen[id] = true
				}
			}
			for rule := range wantSubjects {
				if !seen[string(rule)] {
					t.Errorf("missing seam advisory log for %s", rule)
				}
			}
		})
	}
}

func evaluateSeamFixture(t *testing.T, store storage.Store, releaseID string) (plan.PlanInput, coregate.GateResult) {
	t.Helper()
	out, err := buildReleaseTransitionEvidence(t.Context(), store, releaseID, "planned", "in_progress", taskservice.ReleaseTransitionIntent{})
	if err != nil {
		t.Fatal(err)
	}
	input, ok := out.Data.(plan.PlanInput)
	if !ok {
		t.Fatalf("plan evidence type = %T", out.Data)
	}
	result, err := runPlanReviewGate(t.Context(), out)
	if err != nil {
		t.Fatal(err)
	}
	return input, result
}

func seamViolations(t *testing.T, result coregate.GateResult) map[plangate.RuleID]review.Finding {
	t.Helper()
	found := make(map[plangate.RuleID]review.Finding)
	for i, violation := range result.Violations {
		if !strings.HasPrefix(violation.Type, "plan.") {
			continue
		}
		finding, ok := planSeamFinding(result.Annotations, i)
		rule := plangate.RuleID(violation.Type)
		if !ok || violation.Severity != "INFO" || finding.RuleID != violation.Type ||
			finding.Source != "deterministic" || finding.Severity != violation.Severity ||
			finding.ActionClass != "" || violation.Description != finding.Message {
			t.Fatalf("invalid seam violation %+v with finding %+v", violation, finding)
		}
		if _, duplicate := found[rule]; duplicate {
			t.Fatalf("unexpected duplicate seam rule %s", rule)
		}
		found[rule] = finding
	}
	return found
}

func taskDependsOnByID(tasks []plan.PlanTask) map[string][]string {
	out := make(map[string][]string)
	for _, task := range tasks {
		if len(task.DependsOn) > 0 {
			out[task.ID] = task.DependsOn
		}
	}
	return out
}

func createCrossRelease(t *testing.T, store storage.Store, projectID, name string) string {
	t.Helper()
	release, err := store.CreateRelease(t.Context(), model.CreateRelease{
		ProjectID: projectID, Name: name, Status: "planned",
	})
	if err != nil {
		t.Fatal(err)
	}
	return release.ID
}

func createCrossPlanTask(t *testing.T, store storage.Store, projectID, releaseID, description, acceptance string) string {
	t.Helper()
	task, err := store.CreateTask(t.Context(), model.CreateTask{
		ProjectID: projectID, ReleaseID: releaseID, Title: "Implementation",
		Description: description, AcceptanceCriteria: acceptance, EstimatedHours: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	return task.ID
}

func createCrossPlanTaskEdge(t *testing.T, store storage.Store, taskID, targetID string) {
	t.Helper()
	if _, err := store.CreateTaskDependency(t.Context(), model.CreateTaskDependency{
		TaskID: taskID, DependsOnTaskID: targetID,
	}); err != nil {
		t.Fatal(err)
	}
}

func createCrossPlanReleaseEdge(t *testing.T, store storage.Store, releaseID, targetReleaseID string) string {
	t.Helper()
	edge, err := store.CreateReleaseDependency(t.Context(), model.CreateReleaseDependency{
		ReleaseID: releaseID, DependsOnReleaseID: targetReleaseID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return edge.ID
}

func TestPlanReviewReadsCommittedCrossReleaseEvidence(t *testing.T) {
	store, project := newPlanSnapshotStore(t)
	release := createCrossRelease(t, store.Store, project, "reviewed")
	other := createCrossRelease(t, store.Store, project, "prerequisite")
	older := createCrossRelease(t, store.Store, project, "old plan")
	target := createCrossPlanTask(t, store.Store, project, other, "Prerequisite work", "Verified")
	unassigned := createCrossPlanTask(t, store.Store, project, "", "Unassigned work", "Verified")
	deleted := createCrossPlanTask(t, store.Store, project, "", "Old work", "Verified")
	description := fmt.Sprintf("Release: %s\nRelease: %s\n[[requires: %s]]\n[[requires: %s]]", older, older, unassigned, deleted)
	source := createCrossPlanTask(t, store.Store, project, release, description, "[[requires: "+unassigned+"]]")
	if err := store.DeleteTask(t.Context(), deleted); err != nil {
		t.Fatal(err)
	}

	createCrossPlanTaskEdge(t, store.Store, source, target)
	releaseEdge := createCrossPlanReleaseEdge(t, store.Store, release, other)
	input, result := evaluateSeamFixture(t, store, release)
	wantTaskReads := []string{target, unassigned, deleted}
	slices.Sort(wantTaskReads)
	if store.transactions != 1 || !slices.Equal(store.taskReads, wantTaskReads) ||
		!slices.Equal(store.releaseReads, []string{release, older}) ||
		!slices.Equal(store.releaseDepFilters, []storage.ReleaseDependencyFilter{{ReleaseID: release}}) ||
		!reflect.DeepEqual(store.taskMemberships, map[string]string{target: other, unassigned: ""}) ||
		len(store.releaseDeps) != 1 || store.releaseDeps[0].ReleaseID != release || store.releaseDeps[0].DependsOnReleaseID != other {
		t.Fatalf("unexpected committed snapshot: transactions=%d task reads=%v release reads=%v filters=%v membership=%v release edges=%v",
			store.transactions, store.taskReads, store.releaseReads, store.releaseDepFilters, store.taskMemberships, store.releaseDeps)
	}
	findings := seamViolations(t, result)
	if !result.Passed || !slices.Equal(taskDependsOnByID(input.Tasks)[source], []string{target}) || len(findings) != 3 ||
		!strings.Contains(findings[plangate.RuleExternalPrerequisiteUntracked].Message, unassigned) ||
		!strings.Contains(findings[plangate.RulePrerequisiteTaskMissing].Message, deleted) ||
		!strings.Contains(findings[plangate.RuleStaleMembershipText].Message, older) {
		t.Fatalf("immediately reviewed cross-release evidence: findings=%v result=%+v", findings, result)
	}

	if err := store.DeleteReleaseDependency(t.Context(), releaseEdge); err != nil {
		t.Fatal(err)
	}
	_, result = evaluateSeamFixture(t, store, release)
	findings = seamViolations(t, result)
	if gap := findings[plangate.RuleCrossReleaseDependencyMissing]; !result.Passed || len(findings) != 4 ||
		gap.TaskID != source || !strings.Contains(gap.Message, target) || !strings.Contains(gap.Message, other) {
		t.Fatalf("missing release relation was not diagnosed: %+v", result)
	}
}

func TestPlanReviewReadsOneCommittedCrossReleaseSnapshot(t *testing.T) {
	store, project := newPlanSnapshotStore(t)
	release := createCrossRelease(t, store.Store, project, "reviewed")
	beforeRelease := createCrossRelease(t, store.Store, project, "prior assignment")
	afterRelease := createCrossRelease(t, store.Store, project, "next assignment")
	source := createCrossPlanTask(t, store.Store, project, release, "Work", "Verified")
	target := createCrossPlanTask(t, store.Store, project, beforeRelease, "Prerequisite work", "Verified")
	createCrossPlanTaskEdge(t, store.Store, source, target)
	releaseEdge := createCrossPlanReleaseEdge(t, store.Store, release, beforeRelease)

	writer, err := sqlite.New(store.path, filepath.Dir(store.path), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	store.rootEvidenceReader = writer
	store.afterRoster = func() {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if err := writer.WithTx(ctx, func(tx storage.Store) error {
			task, err := tx.GetTask(ctx, target)
			if err != nil {
				return err
			}
			if _, err := tx.UpdateTask(ctx, task.ID, model.UpdateTaskData{ReleaseID: &afterRelease, ExpectedUpdatedAt: &task.UpdatedAt}); err != nil {
				return err
			}
			if err := tx.DeleteReleaseDependency(ctx, releaseEdge); err != nil {
				return err
			}
			_, err = tx.CreateReleaseDependency(ctx, model.CreateReleaseDependency{ReleaseID: release, DependsOnReleaseID: afterRelease})
			return err
		}); err != nil {
			t.Fatalf("committing cross-release change: %v", err)
		}
	}

	for _, wantRelease := range []string{beforeRelease, afterRelease} {
		input, result := evaluateSeamFixture(t, store, release)
		if store.taskMemberships[target] != wantRelease || len(store.releaseDeps) != 1 ||
			store.releaseDeps[0].DependsOnReleaseID != wantRelease ||
			!slices.Equal(taskDependsOnByID(input.Tasks)[source], []string{target}) ||
			!result.Passed || len(seamViolations(t, result)) != 0 {
			t.Errorf("mixed cross-release snapshot: want=%s membership=%v release edges=%v plan=%+v", wantRelease, store.taskMemberships, store.releaseDeps, result)
		}
		store.afterRoster = nil
	}
	if store.transactions != 2 || len(store.taskReads) != 2 || len(store.releaseDepFilters) != 2 {
		t.Errorf("wrong snapshot call counts: transactions=%d membership=%v release edges=%v",
			store.transactions, store.taskReads, store.releaseDepFilters)
	}
}

func TestPlanReviewCrossReleaseReadFailures(t *testing.T) {
	for _, stage := range []string{"membership", "release edges", "both", "task edges", "release label", "cancellation"} {
		t.Run(stage, func(t *testing.T) {
			store, project := newPlanSnapshotStore(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			release := createCrossRelease(t, store.Store, project, "reviewed")
			label := createCrossRelease(t, store.Store, project, "old plan")
			target := createCrossPlanTask(t, store.Store, project, label, "Prerequisite work", "Verified")
			deleted := createCrossPlanTask(t, store.Store, project, "", "Old work", "Verified")
			member := createCrossPlanTask(t, store.Store, project, release, "Other work", "Verified")
			source := createCrossPlanTask(t, store.Store, project, release, "Release: "+label+"\nBacklog",
				fmt.Sprintf("[[requires: %s]] [[requires: %s]]", member, deleted))
			if err := store.DeleteTask(t.Context(), deleted); err != nil {
				t.Fatal(err)
			}
			createCrossPlanTaskEdge(t, store.Store, source, target)
			createCrossPlanReleaseEdge(t, store.Store, release, label)

			readErr := errors.New("injected backend failure")
			switch stage {
			case "membership":
				store.taskReadErr = readErr
			case "release edges":
				store.releaseDepErr = readErr
			case "both":
				store.taskReadErr, store.releaseDepErr = readErr, readErr
			case "task edges":
				store.edgeErr = readErr
				store.partial = []model.TaskDependency{{TaskID: source, DependsOnTaskID: target}}
			case "release label":
				store.labelReadErr, store.labelErrorID = readErr, label
			case "cancellation":
				store.beforeMembership = cancel
			}
			input, roster, err := plan.LoadPlanInput(ctx, store, release)
			if stage == "cancellation" {
				if !errors.Is(err, context.Canceled) || roster != nil || len(input.Tasks) != 0 {
					t.Fatalf("cancelled optional read returned input=%+v roster=%v err=%v", input, roster, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			result, err := runPlanReviewGate(ctx, coregate.StageOutput{Data: input})
			if err != nil || !result.Passed {
				t.Fatalf("optional failure changed verdict: %+v, %v", result, err)
			}
			findings := seamViolations(t, result)
			want := map[plangate.RuleID]bool{
				plangate.RuleStaleMembershipText:     true,
				plangate.RuleUntrackedPrerequisite:   stage != "task edges",
				plangate.RuleZeroEdgeRelease:         stage != "task edges",
				plangate.RulePrerequisiteTaskMissing: stage != "membership" && stage != "both",
				plangate.RuleCrossReleaseUnavailable: stage == "membership" || stage == "release edges" || stage == "both",
				plangate.RuleGraphUnavailable:        stage == "task edges",
			}
			for rule, finding := range findings {
				if !want[rule] || strings.Contains(finding.Message, readErr.Error()) {
					t.Errorf("unexpected finding %+v", finding)
				}
			}
			for rule, expected := range want {
				if _, exists := findings[rule]; exists != expected {
					t.Errorf("finding %s present=%t, want %t, findings=%v", rule, exists, expected, findings)
				}
			}
			wantCue := "Release: " + label
			if stage == "release label" {
				wantCue = "Backlog"
			}
			if cue := findings[plangate.RuleStaleMembershipText].Message; !strings.Contains(cue, wantCue) {
				t.Errorf("membership advisory %q omitted %q", cue, wantCue)
			}
			outbound := taskDependsOnByID(input.Tasks)[source]
			if stage == "task edges" && len(outbound) != 0 || stage != "task edges" && !slices.Equal(outbound, []string{target}) {
				t.Errorf("optional failure unexpectedly changed task edges: %v", outbound)
			}
		})
	}
}
