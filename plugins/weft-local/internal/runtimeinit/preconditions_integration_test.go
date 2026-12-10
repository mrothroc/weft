package runtimeinit_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/storage"
	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

type designApprovalFixture struct {
	plugin *weftlocal.Plugin
	store  *pluginsqlite.SQLiteStore
	taskID string
}

func newDesignApprovalFixture(t *testing.T) *designApprovalFixture {
	t.Helper()
	root := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(root, "approval.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithClaimAuthorshipEnforcement())
	if err != nil {
		t.Fatal(err)
	}
	f := &designApprovalFixture{plugin: plugin, store: store}
	var project model.Project
	if err := json.Unmarshal(f.call(t, "projects", map[string]any{"action": "create", "name": "approval"}), &project); err != nil {
		t.Fatal(err)
	}
	var task model.Task
	if err := json.Unmarshal(f.call(t, "tasks", map[string]any{"action": "create", "project_id": project.ID, "name": "design approval", "needs_design": true}), &task); err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStatusNeedsDesign {
		t.Fatalf("created status = %s, want needs_design", task.Status)
	}
	f.taskID = task.ID
	return f
}

func (f *designApprovalFixture) request(t *testing.T, tool string, params map[string]any) (json.RawMessage, error) {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return f.plugin.HandleRequest(context.Background(), tool, raw)
}

func (f *designApprovalFixture) call(t *testing.T, tool string, params map[string]any) json.RawMessage {
	t.Helper()
	raw, err := f.request(t, tool, params)
	if err != nil {
		t.Fatalf("%s %s: %v", tool, params["action"], err)
	}
	return raw
}

func (f *designApprovalFixture) history(t *testing.T) []model.StatusTransition {
	t.Helper()
	rows, err := f.store.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: f.taskID})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func (f *designApprovalFixture) assertClearRefusal(t *testing.T) {
	t.Helper()
	before, err := f.store.GetTask(context.Background(), f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	history := f.history(t)
	_, err = f.request(t, "tasks", map[string]any{"action": "update", "id": f.taskID, "status": "in_progress"})
	if err == nil {
		t.Error("update with audited clear and no approved design review succeeded, want refusal")
	} else {
		for _, want := range []string{"has no approved design review", "an audited design clear (design_cleared_by + design_cleared_reason) is recorded", "authorises a handoff, not a missing design", "does not satisfy approved_design_if_required", "designs review", "audited operator override approval", "recorded separately from a review"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal message missing %q: %v", want, err)
			}
		}
	}
	after, err := f.store.GetTask(context.Background(), f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if before.Status != model.TaskStatusClaimed || before.ClaimedBy != "implementer" {
		t.Fatalf("bad claimed fixture: %#v", before)
	}
	if before.Status != after.Status || before.ClaimedBy != after.ClaimedBy || before.AssignedTo != after.AssignedTo || !reflect.DeepEqual(before.ClaimedAt, after.ClaimedAt) {
		t.Errorf("refused update changed lifecycle: before=%#v after=%#v", before, after)
	}
	if got := f.history(t); !reflect.DeepEqual(history, got) {
		t.Errorf("refused update changed status history: before=%#v after=%#v", history, got)
	}
}

func TestApprovedDesignIfRequired_AuditedClearUpdateRefused(t *testing.T) {
	f := newDesignApprovalFixture(t)
	f.call(t, "tasks", map[string]any{"action": "update", "id": f.taskID, "status": "todo", "design_cleared_by": "operator", "design_cleared_reason": "handoff authorised"})
	found := false
	for _, row := range f.history(t) {
		if row.FromStatus == "needs_design" && row.ToStatus == "todo" && row.ChangedBy == "operator" && row.Reason == "design cleared (not required): handoff authorised" {
			found = true
		}
	}
	if !found {
		t.Fatal("real transition-clear writer did not persist expected audit bytes")
	}
	f.call(t, "tasks", map[string]any{"action": "claim", "task_id": f.taskID, "agent_id": "implementer"})
	f.assertClearRefusal(t)
}

func (f *designApprovalFixture) approvedDesign(t *testing.T, author string) {
	t.Helper()
	// Seed untrusted approval-shaped authorship evidence for negative permission controls.
	design, err := f.store.CreateDesign(context.Background(), model.CreateDesign{TaskID: f.taskID, Content: "historical design", Author: author})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec("UPDATE designs SET status='approved', reviewed_at=updated_at WHERE id=?", design.ID); err != nil {
		t.Fatal(err)
	}
}

func (f *designApprovalFixture) approvedReview(t *testing.T) {
	t.Helper()
	task, err := f.store.GetTask(context.Background(), f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status == model.TaskStatusTodo {
		f.call(t, "tasks", map[string]any{"action": "update", "id": f.taskID, "status": "needs_design"})
	}
	design, err := f.store.GetDesignByTaskID(context.Background(), f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	content := runtimeAttestationContent
	if _, err := f.store.UpdateDesign(context.Background(), design.ID, model.UpdateDesign{Content: &content}); err != nil {
		t.Fatal(err)
	}
	var review struct {
		ID string `json:"structural_review_id"`
	}
	if err := json.Unmarshal(f.call(t, "designs", map[string]any{"action": "review", "task_id": f.taskID}), &review); err != nil {
		t.Fatal(err)
	}
	f.call(t, "designs", map[string]any{"action": "attest", "task_id": f.taskID, "structural_review_id": review.ID, "reviewer_id": "independent-reviewer", "reviewer_kind": "human", "verdict": "APPROVED"})
}

func (f *designApprovalFixture) assertProceeds(t *testing.T) {
	t.Helper()
	f.call(t, "tasks", map[string]any{"action": "update", "id": f.taskID, "status": "in_progress"})
	task, err := f.store.GetTask(context.Background(), f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStatusInProgress || task.ClaimedBy != "implementer" {
		t.Fatalf("approved review did not admit implementation: %#v", task)
	}
}

func assertClaimOutcome(t *testing.T, raw json.RawMessage, want string) {
	t.Helper()
	var response struct {
		Authorship *struct {
			Outcome string `json:"outcome"`
		} `json:"authorship"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if response.Authorship == nil || response.Authorship.Outcome != want {
		t.Fatalf("claim outcome want %s; response: %s", want, raw)
	}
}

func TestApprovedDesignIfRequired_AuditedClearApprovedReviewProceeds(t *testing.T) {
	f := newDesignApprovalFixture(t)
	f.call(t, "tasks", map[string]any{"action": "update", "id": f.taskID, "status": "todo", "design_cleared_by": "operator", "design_cleared_reason": "handoff authorised"})
	f.call(t, "designs", testfixture.DesignInput(map[string]any{"action": "store", "task_id": f.taskID, "agent_id": "implementer"}, runtimeAttestationContent))
	f.approvedReview(t)
	f.call(t, "tasks", map[string]any{"action": "claim", "task_id": f.taskID, "agent_id": "implementer"})
	f.assertProceeds(t)
}

func TestApprovedDesignIfRequired_AuditedHandoffProducer(t *testing.T) {
	f := newDesignApprovalFixture(t)
	f.approvedDesign(t, "original-author")
	f.approvedReview(t)
	raw := f.call(t, "tasks", map[string]any{"action": "claim", "task_id": f.taskID, "agent_id": "implementer", "design_cleared_by": " operator ", "design_cleared_reason": " author unavailable "})
	assertClaimOutcome(t, raw, "WAIVED")
	found := false
	for _, row := range f.history(t) {
		if row.ToStatus == "claimed" && row.ChangedBy == "implementer" && row.Reason == "task claimed under audited design-authorship handoff by operator: author unavailable" {
			found = true
		}
	}
	if !found {
		t.Fatal("real handoff writer did not persist expected audit bytes")
	}
	// Invalidate the governing revision after the handoff. The handoff alone
	// cannot authorize implementation.
	design, err := f.store.GetDesignByTaskID(t.Context(), f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.UpdateDesign(t.Context(), design.ID, model.UpdateDesign{Content: &design.Content}); err != nil {
		t.Fatal(err)
	}
	f.assertClearRefusal(t)
	f.approvedReview(t)
	f.call(t, "tasks", map[string]any{"action": "claim", "task_id": f.taskID, "agent_id": "implementer", "design_cleared_by": "operator", "design_cleared_reason": "author unavailable"})
	f.assertProceeds(t)
}

func TestApprovedDesignIfRequired_UnenrolledLegacyDoesNotGovernAuthorship(t *testing.T) {
	f := newDesignApprovalFixture(t)
	f.approvedDesign(t, "")
	// Unenrolled legacy approval is an explicit refusal control.
	raw := f.call(t, "tasks", map[string]any{"action": "claim", "task_id": f.taskID, "agent_id": "implementer"})
	assertClaimOutcome(t, raw, "NOT_APPLICABLE")
	for _, row := range f.history(t) {
		if row.ToStatus == "claimed" && row.Reason != "task claimed" {
			t.Fatalf("unrecorded author laundered as handoff: %#v", row)
		}
	}
	_, err := f.request(t, "tasks", map[string]any{"action": "update", "id": f.taskID, "status": "in_progress"})
	if err == nil || !strings.Contains(err.Error(), "designs attest") {
		t.Fatalf("unenrolled legacy admitted: %v", err)
	}
}

func TestApprovedDesignIfRequired_RejectsStructuralReceiptWithForgedApproval(t *testing.T) {
	f := newDesignApprovalFixture(t)
	f.approvedDesign(t, "implementer")
	if _, err := f.store.CreateReviewResult(context.Background(), model.CreateReviewResult{TaskID: f.taskID, ReviewType: model.ReviewTypeDesign, Verdict: model.ReviewVerdictApproved, FindingsJSON: "[]", EvidenceJSON: `{"kind":"design_structural_review"}`}); err != nil {
		t.Fatal(err)
	}
	f.call(t, "tasks", map[string]any{"action": "claim", "task_id": f.taskID, "agent_id": "implementer"})
	_, err := f.request(t, "tasks", map[string]any{"action": "update", "id": f.taskID, "status": "in_progress"})
	if err == nil || !strings.Contains(err.Error(), "no approved design review") {
		t.Fatalf("structural receipt granted implementation: %v", err)
	}
}

func TestApprovedDesignIfRequired_ActualStructuralReviewDoesNotAdmitImplementation(t *testing.T) {
	f := newDesignApprovalFixture(t)
	content := `<problem_analysis>context</problem_analysis><proposed_solution>existing solution<alternatives_considered>other</alternatives_considered></proposed_solution><implementation_plan>implement<phases>test</phases></implementation_plan><technical_decisions>reuse</technical_decisions><testing_strategy>verify</testing_strategy><risk_assessment>compatibility</risk_assessment>`
	if _, err := f.store.CreateDesign(context.Background(), model.CreateDesign{TaskID: f.taskID, Content: content, Author: "implementer"}); err != nil {
		t.Fatal(err)
	}
	f.call(t, "designs", map[string]any{"action": "review", "task_id": f.taskID})
	f.call(t, "tasks", map[string]any{"action": "claim", "task_id": f.taskID, "agent_id": "implementer"})
	_, err := f.request(t, "tasks", map[string]any{"action": "update", "id": f.taskID, "status": "in_progress"})
	if err == nil || !strings.Contains(err.Error(), "no approved design review") {
		t.Fatalf("structural review admitted implementation: %v", err)
	}
}
