package reviewadapter

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	coreresult "wefthq.dev/weft/core/result"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/sdlc-contract/plangate"
)

const testDesignContent = `<problem_analysis>problem</problem_analysis>
<proposed_solution>solution</proposed_solution>
<implementation_plan>plan</implementation_plan>
<technical_decisions>decisions</technical_decisions>
<testing_strategy>tests</testing_strategy>
<risk_assessment>risks</risk_assessment>`

func TestReviewResponseFromResultPreservesFindingMetadata(t *testing.T) {
	original := pluginreview.ReviewResult{
		Source:      "local-code-review",
		Score:       77,
		Disposition: pluginreview.DispositionNeedsRevision,
		Findings: []pluginreview.Finding{
			{
				Severity:       "HIGH",
				Category:       "Correctness",
				File:           "pkg/a.go",
				Line:           42,
				Message:        "metadata must survive",
				Recommendation: new("copy all fields"),
				TaskID:         "task-123",
				Source:         "context",
				ActionClass:    "ESCALATE",
			},
		},
	}
	core, err := pluginreview.ToCoreResult(original, "local-code-review")
	if err != nil {
		t.Fatalf("ToCoreResult: %v", err)
	}
	roundTripped, err := reviewResultFromCore(&core)
	if err != nil {
		t.Fatalf("reviewResultFromCore: %v", err)
	}

	resp := ReviewResponseFromResult(roundTripped)
	if len(resp.Findings) != 1 {
		t.Fatalf("findings length = %d, want 1", len(resp.Findings))
	}
	got := resp.Findings[0]
	want := original.Findings[0]
	if got.File != want.File {
		t.Errorf("File = %q, want %q", got.File, want.File)
	}
	if got.Line != want.Line {
		t.Errorf("Line = %d, want %d", got.Line, want.Line)
	}
	if got.TaskID != want.TaskID {
		t.Errorf("TaskID = %q, want %q", got.TaskID, want.TaskID)
	}
	if got.Source != want.Source {
		t.Errorf("Source = %q, want %q", got.Source, want.Source)
	}
	if got.ActionClass != want.ActionClass {
		t.Errorf("ActionClass = %q, want %q", got.ActionClass, want.ActionClass)
	}
}

func TestPlanSeamFindingRendersWithLegacyFinding(t *testing.T) {
	findings := []pluginreview.Finding{
		{
			RuleID: string(plangate.RuleCapstoneOrphan), Severity: "INFO", Category: "Dependencies",
			Source: "deterministic", TaskID: "12", Message: "Capstone task 12 cannot reach task 24.",
			Recommendation: new("Add the missing prerequisite edge."),
		},
		{Severity: "INFO", Category: "Review", Source: "context", Message: "Legacy context finding", Recommendation: new("")},
	}
	core, err := pluginreview.ToCoreResult(pluginreview.ReviewResult{
		Source: "local", Disposition: pluginreview.DispositionApproved, Findings: findings,
	}, "plan_review")
	if err != nil {
		t.Fatal(err)
	}
	result, err := reviewResultFromCore(&core)
	if err != nil {
		t.Fatal(err)
	}
	response := ReviewResponseFromResult(result)
	report := FormatCLI(response)
	for _, finding := range findings {
		if !strings.Contains(report, finding.Message) {
			t.Errorf("report omitted %q: %s", finding.Message, report)
		}
	}
	mcp, err := FormatMCP(response)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Findings []pluginreview.Finding `json:"findings"`
	}
	if err := json.Unmarshal([]byte(mcp), &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.Findings, findings) || strings.Count(mcp, `"rule_id"`) != 1 ||
		strings.Contains(mcp, `"subject_task_ids"`) {
		t.Fatalf("rendered findings = %s", mcp)
	}
}

func TestReviewResponseJSONWireShape(t *testing.T) {
	resp := ReviewResponse{
		Status: "approved",
		Findings: []pluginreview.Finding{
			{
				Severity:       "info",
				Category:       "docs",
				Message:        "ok",
				Recommendation: new("ship"),
			},
		},
		RawReviewText: "raw",
		ParsedSummary: "summary",
	}
	got, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal ReviewResponse: %v", err)
	}
	want := `{"status":"approved","findings":[{"severity":"info","category":"docs","message":"ok","recommendation":"ship"}],"raw_review_text":"raw","parsed_summary":"summary"}`
	if string(got) != want {
		t.Fatalf("ReviewResponse JSON = %s, want %s", got, want)
	}
}

func TestApplyDesignReviewSideEffectsRejectsScoredApproval(t *testing.T) {
	_, _, _, design := newReviewAdapterDesignFixture(t)
	rr := pluginreview.ReviewResult{Disposition: pluginreview.DispositionApproved, Score: 100}
	cr, err := pluginreview.ToCoreResult(rr, "design_review")
	if err != nil {
		t.Fatal(err)
	}
	if err = ApplyDesignReviewSideEffects(context.Background(), DesignReviewSideEffectsRequest{Design: design, Result: &cr}); err == nil {
		t.Fatal("scored approval was accepted as structural evidence")
	}
}

func TestApplyDesignReviewSideEffectsRequiresRecorder(t *testing.T) {
	_, _, _, design := newReviewAdapterDesignFixture(t)
	cr, err := runLocalDesignReviewFixture(context.Background(), design.Content, design.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	err = ApplyDesignReviewSideEffects(context.Background(), DesignReviewSideEffectsRequest{Design: design, Result: cr})
	if err == nil || !strings.Contains(err.Error(), "structural review result service is required") {
		t.Fatalf("missing recorder must fail closed at the adapter, got %v", err)
	}
}

func newReviewAdapterDesignFixture(t *testing.T) (*pluginservice.DesignService, *sqlite.SQLiteStore, string, *model.Design) {
	t.Helper()
	tmpDir := t.TempDir()
	store, err := sqlite.New(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	hostStore := store

	project, err := hostStore.CreateProject(context.Background(), model.CreateProject{Name: "reviewadapter fixture"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(context.Background(), model.CreateTask{
		ProjectID: project.ID,
		Title:     "reviewadapter fixture task",
		Status:    string(model.TaskStatusNeedsDesign),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	svc := pluginservice.NewDesignService(hostStore,
		pluginservice.WithTaskStore(hostStore),
		pluginservice.WithStatusLogStore(hostStore),
		pluginservice.WithReviewResultStore(hostStore),
	)
	design, err := svc.Create(context.Background(), model.CreateDesign{
		TaskID:  task.ID,
		Content: testDesignContent,
	})
	if err != nil {
		t.Fatalf("Create design: %v", err)
	}
	return svc, store, task.ID, design
}

func TestGateResultRejectsMalformedStructuralApproval(t *testing.T) {
	cr, err := runLocalDesignReviewFixture(context.Background(), testDesignContent, "fixture-task")
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err = json.Unmarshal(cr.Details, &wire); err != nil {
		t.Fatal(err)
	}
	wire["disposition"] = "APPROVED"
	cr.Details, err = json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = GateResultFromCoreResult("design_review", cr); err == nil {
		t.Fatal("malformed structural approval accepted by generic fallback")
	}
}

func TestApplyDesignReviewSideEffectsRejectedDoesNotMutate(t *testing.T) {
	svc, store, taskID, design := newReviewAdapterDesignFixture(t)
	ctx := context.Background()
	before, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	legacy := pluginreview.ReviewResult{Disposition: "REJECTED"}
	cr, err := pluginreview.ToCoreResult(legacy, "design_review")
	if err != nil {
		t.Fatal(err)
	}
	if err = ApplyDesignReviewSideEffects(ctx, DesignReviewSideEffectsRequest{Design: design, Result: &cr, ReviewResultService: pluginservice.NewReviewResultService(store)}); err == nil {
		t.Fatal("legacy rejected input accepted by structural recorder")
	}
	after, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(ctx, design.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(design, got) {
		t.Fatal("rejected input mutated task or design")
	}
}

func runLocalDesignReviewFixture(ctx context.Context, content, taskID string) (*coreresult.Result, error) {
	input := designgate.DesignInput{Document: designgate.ParseSections(content), TaskID: taskID, ProjectID: "project"}
	noHits := func(context.Context, string, string, int) ([]designgate.DecisionSummary, error) { return nil, nil }
	return RunLocalDesignReview(ctx, input, noHits)
}
