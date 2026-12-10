package weftlocal

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

func TestDesignReviewFindingsRoundTrip_NeedsRevisionStatusAndGetByTask(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	taskID := createTaskForDesignReviewFindings(t, p, ctx)
	design := seedDesignForReviewFindings(t, p, ctx, taskID, incompleteDesignReviewContent())

	review := reviewDesignForFindings(t, p, ctx, map[string]any{
		"action":  "review",
		"task_id": taskID,
	})
	if review.Status != model.ReviewVerdictNeedsRevision {
		t.Fatalf("review status = %q, want %q", review.Status, model.ReviewVerdictNeedsRevision)
	}
	if len(review.Findings) == 0 || strings.TrimSpace(review.Findings[0].Message) == "" {
		t.Fatalf("review findings missing non-empty message: %+v", review.Findings)
	}

	statusByID := statusDesignForFindings(t, p, ctx, map[string]any{
		"action": "status",
		"id":     design.ID,
	})
	assertNeedsRevisionFindings(t, "status by id", statusByID)

	statusByTask := statusDesignForFindings(t, p, ctx, map[string]any{
		"action":  "status",
		"task_id": taskID,
	})
	assertNeedsRevisionFindings(t, "status by task_id", statusByTask)

	statusWithSession := statusDesignForFindings(t, p, ctx, map[string]any{
		"action":     "status",
		"task_id":    taskID,
		"session_id": "local-review-session",
	})
	assertNeedsRevisionFindings(t, "status with session_id", statusWithSession)

	gotByTask := getDesignByTaskForFindings(t, p, ctx, taskID)
	if gotByTask.ID != design.ID {
		t.Fatalf("get_by_task id = %q, want %q", gotByTask.ID, design.ID)
	}
	if gotByTask.TaskID != taskID {
		t.Fatalf("get_by_task task_id = %q, want %q", gotByTask.TaskID, taskID)
	}
	if gotByTask.Content != design.Content {
		t.Fatalf("get_by_task content mismatch")
	}
	assertNeedsRevisionFindings(t, "get_by_task", gotByTask.designStatusResponse)

	results, err := p.services.workflow.Designs.ReviewResultStore().ListReviewResults(ctx, storage.ReviewResultFilter{
		TaskID:     taskID,
		ReviewType: model.ReviewTypeDesign,
		Limit:      1,
	})
	if err != nil {
		t.Fatalf("list review results: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("review results count = %d, want 1", len(results))
	}
	if strings.TrimSpace(results[0].FindingsJSON) == "" || results[0].FindingsJSON == "[]" {
		t.Fatalf("persisted FindingsJSON = %q, want non-empty findings", results[0].FindingsJSON)
	}
}

func TestDesignReviewFindingsRoundTrip_StructuralPassHasNoFindings(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	taskID := createTaskForDesignReviewFindings(t, p, ctx)
	if _, err := p.services.entity.Tasks.TransitionTask(ctx, taskID, service.TaskTransitionCommand{Status: model.TaskStatusNeedsDesign}); err != nil {
		t.Fatal(err)
	}
	design, err := p.store.CreateDesign(ctx, model.CreateDesign{TaskID: taskID, Content: approvedDesignReviewContent(t), Author: "review-findings-author"})
	if err != nil {
		t.Fatal(err)
	}

	review := reviewDesignForFindings(t, p, ctx, map[string]any{
		"action":  "review",
		"task_id": taskID,
	})
	if review.Status != model.ReviewVerdictStructuralPreconditionPassed {
		t.Fatalf("review status = %q, want %q; findings=%+v", review.Status, model.ReviewVerdictStructuralPreconditionPassed, review.Findings)
	}
	if len(review.Findings) != 0 {
		t.Fatalf("review findings = %+v, want none", review.Findings)
	}

	status := statusDesignForFindings(t, p, ctx, map[string]any{
		"action": "status",
		"id":     design.ID,
	})
	if status.Verdict != model.ReviewVerdictStructuralPreconditionPassed {
		t.Fatalf("status verdict = %q, want %q", status.Verdict, model.ReviewVerdictStructuralPreconditionPassed)
	}
	if status.FindingsCount != 0 {
		t.Fatalf("status findings_count = %d, want 0", status.FindingsCount)
	}
	if len(status.Findings) != 0 {
		t.Fatalf("status findings = %+v, want none", status.Findings)
	}
	attestHandlerDesign(t, p, taskID)
	approved, err := p.store.GetDesign(ctx, design.ID)
	if err != nil {
		t.Fatalf("get design after attestation: %v", err)
	}
	if approved.Status != string(model.DesignStatusApproved) {
		t.Fatalf("design status after attestation = %q, want %q", approved.Status, model.DesignStatusApproved)
	}
	task, err := p.services.entity.Tasks.Get(ctx, taskID)
	if err != nil {
		t.Fatalf("get task after attestation: %v", err)
	}
	if task.Status != model.TaskStatusReadyForImplementation {
		t.Fatalf("task status after attestation = %q, want %q", task.Status, model.TaskStatusReadyForImplementation)
	}
}

func TestDesignCreateThenReview_MissingSectionYieldsNeedsRevision(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	taskID := createTaskForDesignReviewFindings(t, p, ctx)

	createResult, err := p.HandleRequest(ctx, "designs", mustMarshal(t, testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID, "agent_id": "review-findings-author"}, "<problem_analysis>only this section</problem_analysis>")))
	if err != nil {
		t.Fatalf("designs create should allow missing sections: %v", err)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createResult, &created); err != nil {
		t.Fatalf("unmarshal create: %v", err)
	}
	if strings.TrimSpace(created.ID) == "" {
		t.Fatalf("designs create returned empty id: %s", createResult)
	}

	review := reviewDesignForFindings(t, p, ctx, map[string]any{
		"action":  "review",
		"task_id": taskID,
	})
	if review.Status != model.ReviewVerdictNeedsRevision {
		t.Fatalf("review status = %q, want %q; findings=%+v", review.Status, model.ReviewVerdictNeedsRevision, review.Findings)
	}
	foundCriticalCompleteness := false
	for _, finding := range review.Findings {
		if finding.Severity == "CRITICAL" && finding.Category == "Completeness" && strings.TrimSpace(finding.Message) != "" {
			foundCriticalCompleteness = true
			break
		}
	}
	if !foundCriticalCompleteness {
		t.Fatalf("review missing CRITICAL Completeness finding with message: %+v", review.Findings)
	}

	status := statusDesignForFindings(t, p, ctx, map[string]any{
		"action":  "status",
		"task_id": taskID,
	})
	assertNeedsRevisionFindings(t, "status by task_id", status)
}

type designReviewResponse struct {
	DesignID string                 `json:"design_id"`
	TaskID   string                 `json:"task_id"`
	Status   string                 `json:"status"`
	Findings []pluginreview.Finding `json:"findings"`
}

type designStatusResponse struct {
	DesignID      string                 `json:"design_id"`
	TaskID        string                 `json:"task_id"`
	Status        string                 `json:"status"`
	Verdict       string                 `json:"verdict"`
	Findings      []pluginreview.Finding `json:"findings"`
	FindingsCount int                    `json:"findings_count"`
}

type designGetByTaskResponse struct {
	ID      string `json:"id"`
	TaskID  string `json:"task_id"`
	Content string `json:"content"`
	designStatusResponse
}

func createTaskForDesignReviewFindings(t *testing.T, p *Plugin, ctx context.Context) string {
	t.Helper()
	projResult, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
		"action": "create",
		"name":   "design-review-findings",
	}))
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	var project struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(projResult, &project); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}

	taskResult, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
		"action":     "create",
		"project_id": project.ID,
		"name":       "Review design findings",
	}))
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	var task struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(taskResult, &task); err != nil {
		t.Fatalf("unmarshal task: %v", err)
	}
	return task.ID
}

func seedDesignForReviewFindings(t *testing.T, p *Plugin, ctx context.Context, taskID, content string) *model.Design {
	t.Helper()
	design, err := p.store.CreateDesign(ctx, model.CreateDesign{
		TaskID:  taskID,
		Content: content,
	})
	if err != nil {
		t.Fatalf("seed design: %v", err)
	}
	return design
}

func reviewDesignForFindings(t *testing.T, p *Plugin, ctx context.Context, args map[string]any) designReviewResponse {
	t.Helper()
	result, err := p.HandleRequest(ctx, "designs", mustMarshal(t, args))
	if err != nil {
		t.Fatalf("designs review: %v", err)
	}
	var review designReviewResponse
	if err := json.Unmarshal(result, &review); err != nil {
		t.Fatalf("unmarshal review: %v", err)
	}
	return review
}

func statusDesignForFindings(t *testing.T, p *Plugin, ctx context.Context, args map[string]any) designStatusResponse {
	t.Helper()
	result, err := p.HandleRequest(ctx, "designs", mustMarshal(t, args))
	if err != nil {
		t.Fatalf("designs status: %v", err)
	}
	var status designStatusResponse
	if err := json.Unmarshal(result, &status); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	return status
}

func getDesignByTaskForFindings(t *testing.T, p *Plugin, ctx context.Context, taskID string) designGetByTaskResponse {
	t.Helper()
	result, err := p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{
		"action":  "get_by_task",
		"task_id": taskID,
	}))
	if err != nil {
		t.Fatalf("designs get_by_task: %v", err)
	}
	var got designGetByTaskResponse
	if err := json.Unmarshal(result, &got); err != nil {
		t.Fatalf("unmarshal get_by_task: %v", err)
	}
	return got
}

func assertNeedsRevisionFindings(t *testing.T, label string, status designStatusResponse) {
	t.Helper()
	if status.Verdict != model.ReviewVerdictNeedsRevision {
		t.Fatalf("%s verdict = %q, want %q", label, status.Verdict, model.ReviewVerdictNeedsRevision)
	}
	if status.FindingsCount <= 0 {
		t.Fatalf("%s findings_count = %d, want > 0", label, status.FindingsCount)
	}
	if len(status.Findings) == 0 || strings.TrimSpace(status.Findings[0].Message) == "" {
		t.Fatalf("%s findings missing non-empty message: %+v", label, status.Findings)
	}
}

func incompleteDesignReviewContent() string {
	return "not a design document"
}

func approvedDesignReviewContent(t *testing.T) string {
	t.Helper()
	payload := map[string]any{
		"problem_analysis": "Agents need retrievable review findings.",
		"proposed_solution": map[string]any{
			"summary":                 "Persist local review findings in the existing review result store.",
			"alternatives_considered": []string{"Do nothing", "Add a separate store"},
		},
		"implementation_plan": map[string]any{
			"phases": []string{"persist results", "surface results"},
		},
		"technical_decisions": "Reuse model.ReviewResult and storage.ReviewResultStore.",
		"testing_strategy":    "Cover review to status and get_by_task round trips.",
		"risk_assessment":     "Cache-write failures must not fail review responses.",
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal approved content: %v", err)
	}
	return string(data)
}
