package reviewadapter_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	coreresult "wefthq.dev/weft/core/result"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	internalreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	weftlocal "wefthq.dev/weft/plugins/weft-local/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/review"
	"wefthq.dev/weft/plugins/weft-local/reviewadapter"
	services "wefthq.dev/weft/plugins/weft-local/servicetest"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// pluginReviewToCoreResultForTest serializes a rich plugin DTO into the
// neutral envelope via the canonical pluginreview.ToCoreResult helper.
func pluginReviewToCoreResultForTest(t *testing.T, rr pluginreview.ReviewResult, gateName string) *coreresult.Result {
	t.Helper()
	cr, err := pluginreview.ToCoreResult(rr, gateName)
	if err != nil {
		t.Fatalf("ToCoreResult: %v", err)
	}
	return &cr
}

// completeXMLContent is a fully-populated design document in the XML-tagged
// format accepted by the local create path. Used to drive a successful
// designs review through the full side-effects pipeline.
const completeXMLContent = `<problem_analysis>real problem analysis</problem_analysis>
<proposed_solution>
real proposed solution
<alternatives_considered>
- option a
</alternatives_considered>
</proposed_solution>
<implementation_plan>
real plan
<phases>
- phase 1
</phases>
</implementation_plan>
<technical_decisions>td</technical_decisions>
<testing_strategy>ts</testing_strategy>
<risk_assessment>ra</risk_assessment>`

// reviewTestEnv assembles the storage + services needed to exercise the
// CLI design-review side-effects flow end-to-end.
type reviewTestEnv struct {
	store    *services.SQLiteStore
	hostSt   *services.SQLiteStore
	taskID   string
	taskSvc  *services.TaskService
	designs  *services.DesignService
	reviewRS *services.ReviewResultService
	reviewSt *spyReviewResultStore
}

type spyReviewResultStore struct {
	base    storage.ReviewResultStore
	creates []weftlocal.CreateReviewResult
}

func (s *spyReviewResultStore) CreateReviewResult(ctx context.Context, p weftlocal.CreateReviewResult) (*weftlocal.ReviewResult, error) {
	s.creates = append(s.creates, p)
	return s.base.CreateReviewResult(ctx, p)
}

func (s *spyReviewResultStore) GetReviewResult(ctx context.Context, id string) (*weftlocal.ReviewResult, error) {
	return s.base.GetReviewResult(ctx, id)
}

func (s *spyReviewResultStore) ListReviewResults(ctx context.Context, filter storage.ReviewResultFilter) ([]weftlocal.ReviewResult, error) {
	return s.base.ListReviewResults(ctx, filter)
}

func (s *spyReviewResultStore) GetLatestReviewResult(ctx context.Context, releaseID, reviewType string) (*weftlocal.ReviewResult, error) {
	return s.base.GetLatestReviewResult(ctx, releaseID, reviewType)
}

func newReviewTestEnv(t *testing.T) *reviewTestEnv {
	t.Helper()
	tmp := t.TempDir()
	store, err := services.NewSQLiteStore(filepath.Join(tmp, "test.db"), tmp, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	hostSt := store

	ctx := context.Background()
	proj, err := hostSt.CreateProject(ctx, weftlocal.CreateProject{Name: "p"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	taskSvc := services.NewTaskService(hostSt)

	// Create the task in needs_design status by passing AcceptanceCriteria (the
	// design enforcer auto-routes to needs_design when AC is empty). Easier:
	// create a regular task and Transition it down to needs_design.
	task, err := taskSvc.Create(ctx, weftlocal.CreateTask{
		ProjectID: proj.ID,
		Title:     "t",
	})
	if err != nil {
		t.Fatalf("Create task: %v", err)
	}
	if _, err := taskSvc.TransitionTask(ctx, task.ID, services.TaskTransitionCommand{Status: weftlocal.TaskStatusNeedsDesign, Reason: "test setup"}); err != nil {
		t.Fatalf("Transition to needs_design: %v", err)
	}

	designs := newDesignServiceFromStore(hostSt)
	reviewSt := &spyReviewResultStore{base: hostSt}
	reviewRS := services.NewReviewResultService(reviewSt,
		services.WithDesignStore(hostSt),
	)

	return &reviewTestEnv{
		store:    store,
		hostSt:   hostSt,
		taskID:   task.ID,
		taskSvc:  taskSvc,
		designs:  designs,
		reviewRS: reviewRS,
		reviewSt: reviewSt,
	}
}

func TestNewDesignServiceFromStore_RefusesUnauditedManualApproval(t *testing.T) {
	env := newReviewTestEnv(t)
	ctx := context.Background()

	design, err := env.designs.Create(ctx, weftlocal.CreateDesign{
		TaskID:  env.taskID,
		Content: completeXMLContent,
	})
	if err != nil {
		t.Fatalf("Create design: %v", err)
	}

	svc := newDesignServiceFromStore(env.hostSt)
	approved := "approved"
	approver := "ops@example.com"
	if _, err := svc.Update(ctx, design.ID, weftlocal.UpdateDesign{Status: &approved, Approver: &approver}); err == nil {
		t.Fatal("ordinary Update admitted unaudited approval")
	}

	got, err := env.store.GetDesign(ctx, design.ID)
	if err != nil {
		t.Fatalf("GetDesign: %v", err)
	}
	if got.Status != "draft" {
		t.Fatalf("refused write changed design: %+v", got)
	}
}

func TestApplyDesignReviewSideEffects_StructuralPassPreservesDesignAndTask(t *testing.T) {
	for _, state := range []weftlocal.TaskStatus{weftlocal.TaskStatusDesignReady, weftlocal.TaskStatusClaimed} {
		t.Run(string(state), func(t *testing.T) { assertStructuralReviewUnchanged(t, state, completeXMLContent) })
	}
}

func TestApplyDesignReviewSideEffects_StructuralPassDoesNotRecoverNeedsDesignTask(t *testing.T) {
	assertStructuralReviewUnchanged(t, weftlocal.TaskStatusNeedsDesign, completeXMLContent)
}

func TestApplyDesignReviewSideEffects_NeedsRevisionDoesNotApprove(t *testing.T) {
	assertStructuralReviewUnchanged(t, weftlocal.TaskStatusDesignReady, "<problem_analysis>incomplete</problem_analysis>")
}

func assertStructuralReviewUnchanged(t *testing.T, state weftlocal.TaskStatus, content string) {
	t.Helper()
	env := newReviewTestEnv(t)
	ctx := context.Background()
	var design *weftlocal.Design
	if state == weftlocal.TaskStatusClaimed {
		if _, err := env.taskSvc.Claim(ctx, env.taskID, "fixture-author"); err != nil {
			t.Fatal(err)
		}
		var err error
		design, err = env.store.CreateDesign(ctx, weftlocal.CreateDesign{TaskID: env.taskID, Content: completeXMLContent, Author: "fixture-author"})
		if err != nil {
			t.Fatal(err)
		}
	} else {
		design = createDesignAndMarkReady(t, env, ctx)
		if state != weftlocal.TaskStatusDesignReady {
			if _, err := env.taskSvc.TransitionTask(ctx, env.taskID, services.TaskTransitionCommand{Status: state, Reason: "structural review fixture"}); err != nil {
				t.Fatal(err)
			}
		}
	}

	before, err := env.store.GetTask(ctx, env.taskID)
	if err != nil {
		t.Fatal(err)
	}
	history, err := env.store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: env.taskID})
	if err != nil {
		t.Fatal(err)
	}
	cr, err := runLocalDesignReviewFixture(ctx, content, env.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if content == "test-unavailable" {
		cr, err = (&internalreview.StructuralDesignReviewResult{ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true, UnableToEvaluate: true, Disposition: internalreview.DispositionUnableToEvaluate, Findings: []internalreview.Finding{}}).ToCoreResult("design_review")
		if err != nil {
			t.Fatal(err)
		}
	}
	var wire map[string]any
	if err = json.Unmarshal(cr.Details, &wire); err != nil {
		t.Fatal(err)
	}
	if transition, exists := wire["status_transition"]; !exists || transition != nil {
		t.Fatalf("status_transition = %v, present=%v; want explicit null", transition, exists)
	}
	if cr.Passed {
		t.Fatal("structural precondition granted approval")
	}
	if err = reviewadapter.ApplyDesignReviewSideEffects(ctx, reviewadapter.DesignReviewSideEffectsRequest{Design: design, Result: cr, ReviewResultService: env.reviewRS}); err != nil {
		t.Fatal(err)
	}
	after, err := env.store.GetTask(ctx, env.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != before.Status {
		t.Fatalf("designs.review changed task status: before=%s after=%s", before.Status, after.Status)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("designs.review changed task record")
	}
	afterHistory, err := env.store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: env.taskID})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(history, afterHistory) {
		t.Fatal("review changed task status history")
	}
	got, err := env.store.GetDesign(ctx, design.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(design, got) {
		t.Fatalf("designs.review changed design record: before=%+v after=%+v", design, got)
	}
	results, err := env.reviewRS.ListByTask(ctx, env.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || !internalreview.IsStructuralDesignEvidence(results[0].EvidenceJSON) {
		t.Fatalf("structural receipt not persisted: %+v", results)
	}
	if results[0].Score != 0 || env.reviewSt.creates[0].Score != 0 || env.reviewSt.creates[0].Content != "" || env.reviewSt.creates[0].Tags != "" {
		t.Fatal("structural receipt acquired score metadata")
	}
}

func createDesignAndMarkReady(t *testing.T, env *reviewTestEnv, ctx context.Context) *weftlocal.Design {
	t.Helper()
	design, err := env.designs.Create(ctx, weftlocal.CreateDesign{
		TaskID:  env.taskID,
		Content: completeXMLContent,
	})
	if err != nil {
		t.Fatalf("Create design: %v", err)
	}
	if err := env.designs.TransitionTaskPath(ctx, env.taskID, "design stored", string(weftlocal.TaskStatusDesignReady)); err != nil {
		t.Fatalf("TransitionTaskPath design_ready: %v", err)
	}
	return design
}

// TestDesignReview_PipelineBlocksJSONContentWithMissingSections is the
// end-to-end pipeline regression for the original bug: JSON content that
// resembles the cloud BFF round-trip but lacks the design sections must
// produce CRITICAL Completeness findings AND a NEEDS_REVISION disposition,
// because the structural gate sees no recognized sections.
//
// The test exercises the production rule-based design pipeline directly.
func TestDesignReview_PipelineBlocksJSONContentWithMissingSections(t *testing.T) {
	content := `{"some_other_key":"value"}`

	input := designgate.DesignInput{
		Document: parseDesignSections(content),
		TaskID:   "t-1",
	}
	result, err := runStructuralDesignPipeline(t, input)
	if err != nil {
		t.Fatalf("pipeline.Run: %v", err)
	}
	if result.Disposition != pluginreview.DispositionNeedsRevision {
		t.Errorf("Disposition = %q, want %q (CRITICAL Completeness must block)",
			result.Disposition, pluginreview.DispositionNeedsRevision)
	}
	criticalCompleteness := 0
	for _, f := range result.Findings {
		if f.Severity == "CRITICAL" && f.Category == "Completeness" {
			criticalCompleteness++
		}
	}
	// One CRITICAL Completeness finding per canonical required section. Pinned
	// to the canonical list (six sections per the R3 E3 design-section
	// adjudication, PR #616) rather than a literal count so the pin tracks the
	// single-sourced contract.
	if want := len(designgate.RequiredSections); criticalCompleteness != want {
		t.Errorf("expected %d CRITICAL Completeness findings, got %d", want, criticalCompleteness)
	}
}

// runStructuralDesignPipeline exercises the production rule-based evaluator.
func emptyDecisionSearch(context.Context, string, string, int) ([]designgate.DecisionSummary, error) {
	return nil, nil
}

func runLocalDesignReviewFixture(ctx context.Context, content, taskID string) (*coreresult.Result, error) {
	input := designgate.DesignInput{Document: designgate.ParseSections(content), TaskID: taskID, ProjectID: "project"}
	return reviewadapter.RunLocalDesignReview(ctx, input, emptyDecisionSearch)
}

func runStructuralDesignPipeline(t *testing.T, input designgate.DesignInput) (*internalreview.StructuralDesignReviewResult, error) {
	t.Helper()
	input.ProjectID = "project"
	return designgate.NewDesignReviewPipeline("local", emptyDecisionSearch).Run(context.Background(), input)
}

// TestDesignReview_PipelineReportsStructuralPassForJSONContentWithAllSections covers the
// happy path: a design stored as JSON (cloud round-trip shape) with all
// required sections completes the structural precondition without approval.
func TestDesignReview_PipelineReportsStructuralPassForJSONContentWithAllSections(t *testing.T) {
	content := `{
		"problem_analysis":"p",
		"proposed_solution":{"approach":"a","alternatives_considered":[{"name":"alt-1"}]},
		"implementation_plan":{"phases":[{"name":"phase-1"}]},
		"technical_decisions":"td",
		"testing_strategy":"ts",
		"risk_assessment":"ra"
	}`

	input := designgate.DesignInput{
		Document: parseDesignSections(content),
		TaskID:   "t-2",
	}
	result, err := runStructuralDesignPipeline(t, input)
	if err != nil {
		t.Fatalf("pipeline.Run: %v", err)
	}
	if result.Disposition != internalreview.StructuralPreconditionPassed {
		t.Errorf("Disposition = %q, want %q (full JSON document completes structural checks); findings: %+v",
			result.Disposition, internalreview.StructuralPreconditionPassed, result.Findings)
	}
}

func TestApplyDesignReviewSideEffects_UnableToEvaluateDoesNotTransition(t *testing.T) {
	for _, state := range []weftlocal.TaskStatus{weftlocal.TaskStatusClaimed, weftlocal.TaskStatusDesignReady} {
		t.Run(string(state), func(t *testing.T) { assertStructuralReviewUnchanged(t, state, "test-unavailable") })
	}
}
