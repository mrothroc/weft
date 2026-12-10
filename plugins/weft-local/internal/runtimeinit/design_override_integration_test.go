package runtimeinit_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	"wefthq.dev/weft/plugins/weft-local/storage"
	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

func overrideDraft(t *testing.T, f *designApprovalFixture) string {
	t.Helper()
	var design model.Design
	raw := f.call(t, "designs", testfixture.DesignInput(map[string]any{"action": "store", "task_id": f.taskID, "agent_id": "implementer"}, runtimeAttestationContent))
	if err := json.Unmarshal(raw, &design); err != nil || design.ID == "" {
		t.Fatalf("draft readback: %s (%v)", raw, err)
	}
	return design.ID
}

func overrideRequest(id string) map[string]any {
	return map[string]any{"action": "update", "design_id": id, "status": "approved", "approver": "on-call operator", "override_reason": "review provider unavailable"}
}

func TestApprovedDesignIfRequired_OperatorOverrideEvidence(t *testing.T) {
	f := newDesignApprovalFixture(t)
	output := f.call(t, "designs", overrideRequest(overrideDraft(t, f)))
	if !strings.Contains(string(output), `"approval_source":"operator_override"`) {
		t.Fatalf("expected committed override provenance: %s", output)
	}
	f.call(t, "tasks", map[string]any{"action": "claim", "task_id": f.taskID, "agent_id": "implementer"})
	f.assertProceeds(t)
	reviews, err := f.store.ListReviewResults(context.Background(), storage.ReviewResultFilter{TaskID: f.taskID})
	if err != nil || len(reviews) != 0 {
		t.Fatalf("override generated reviews: %v (%v)", reviews, err)
	}
	audit, err := json.Marshal(f.history(t))
	if err != nil || !strings.Contains(string(audit), `"design_approval":{"approval_source":"operator_override"`) || !strings.Contains(string(audit), `"receipt_id":"`) {
		t.Fatalf("work entry did not record override satisfaction: %s (%v)", audit, err)
	}
}

func TestApprovedDesignIfRequired_UnauditedApprovalRefused(t *testing.T) {
	for _, marker := range []string{"bare", "forged_review_marker"} {
		t.Run(marker, func(t *testing.T) {
			f := newDesignApprovalFixture(t)
			f.approvedDesign(t, "implementer")
			ctx := context.Background()
			if marker == "forged_review_marker" {
				_, err := f.store.CreateReviewResult(ctx, model.CreateReviewResult{TaskID: f.taskID, ReviewType: model.ReviewTypeDesign, Verdict: model.ReviewVerdictApproved, EvidenceJSON: `{"kind":"design_operator_override","approved_by":"system:mcp-update"}`})
				if err != nil {
					t.Fatal(err)
				}
			}
			f.call(t, "tasks", map[string]any{"action": "claim", "task_id": f.taskID, "agent_id": "implementer"})
			registry, err := runtimeinit.NewPreconditionRegistry(f.store)
			if err != nil {
				t.Fatal(err)
			}
			precondition, err := registry.Lookup(process.CommonNamespace, "approved_design_if_required")
			if err != nil {
				t.Fatal(err)
			}
			if err := precondition(ctx, process.TransitionSubject{ID: f.taskID}); err == nil {
				t.Fatal("unaudited design approval admitted implementation precondition")
			}
			before := f.history(t)
			_, err = f.request(t, "tasks", map[string]any{"action": "update", "id": f.taskID, "status": "in_progress"})
			if err == nil {
				t.Fatal("unaudited design approval admitted implementation")
			}
			if !strings.Contains(err.Error(), "designs review --task-id") || !strings.Contains(err.Error(), "--override-reason") {
				t.Fatalf("unaudited approval refusal lacks recovery commands: %v", err)
			}
			if !reflect.DeepEqual(before, f.history(t)) {
				t.Fatal("refused transition changed history")
			}
		})
	}
}

func TestDesignOperatorOverride_RefusesDispatchOwnership(t *testing.T) {
	for _, tc := range []struct{ name, sql, hint string }{
		{"pending_pool_run", `INSERT INTO task_queue(id,task_id,task_spec) VALUES('pool-owner',?,'{}')`, "let it settle"},
		{"adhoc_acquisition", `INSERT INTO adhoc_task_guards(task_id,binding_id,reservation_id,authority_id,authority_locator,run_id,attempt,lease_token,lease_generation,actor_id,source_root,request_digest,phase,receipt)
			VALUES(?,'binding','reservation','authority','locator','run',1,'token','1','executor','root','digest','active','{}')`, "let it settle"},
		{"orphaned_lock", "UPDATE tasks SET locked_by='abandoned-acquisition' WHERE id=?", "unlock_legacy_completion_lock"},
		{"worker_credentials", "", "local operator"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDesignApprovalFixture(t)
			id := overrideDraft(t, f)
			if tc.sql == "" {
				t.Setenv("WEFT_WORKER_CREDENTIAL", "worker-context")
			} else if _, err := f.store.DB().Exec(tc.sql, f.taskID); err != nil {
				t.Fatal(err)
			}
			_, err := f.request(t, "designs", overrideRequest(id))
			if err == nil || !strings.Contains(err.Error(), tc.hint) {
				t.Fatalf("expected %s refusal and guidance: %v", tc.name, err)
			}
			design, err := f.store.GetDesign(t.Context(), id)
			if err != nil || design.Status != "draft" {
				t.Fatalf("refusal changed draft: %+v (%v)", design, err)
			}
		})
	}
}

func TestDesignOperatorOverride_RollsBack(t *testing.T) {
	for _, tc := range []struct{ name, fault, code string }{
		{"design_cas", `CREATE TRIGGER reject_override BEFORE UPDATE ON designs
			WHEN NEW.status='approved' BEGIN SELECT RAISE(IGNORE); END`, "CONFLICT"},
		{"evidence_insert", `CREATE TRIGGER reject_override BEFORE INSERT ON design_operator_overrides
			BEGIN SELECT RAISE(ABORT,'override audit fixture'); END`, "INTERNAL"},
		{"history_write", `CREATE TRIGGER reject_override BEFORE INSERT ON task_status_log
			WHEN NEW.to_status='ready_for_implementation' BEGIN SELECT RAISE(ABORT,'override history fixture'); END`, "INTERNAL"},
		{"commit", `CREATE TABLE override_commit_fixture (task_id TEXT REFERENCES tasks(id) DEFERRABLE INITIALLY DEFERRED);
			CREATE TRIGGER reject_override AFTER INSERT ON design_operator_overrides
			BEGIN INSERT INTO override_commit_fixture VALUES ('missing-task'); END`, "INTERNAL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDesignApprovalFixture(t)
			id := overrideDraft(t, f)
			ctx := t.Context()
			before, err := f.store.GetDesign(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			task, err := f.store.GetTask(ctx, f.taskID)
			if err != nil {
				t.Fatal(err)
			}
			history := f.history(t)
			if _, err := f.store.DB().Exec(tc.fault); err != nil {
				t.Fatal(err)
			}
			_, err = f.request(t, "designs", overrideRequest(id))
			if err == nil || !strings.Contains(err.Error(), tc.code) {
				t.Fatalf("expected %s override refusal: %v", tc.name, err)
			}
			after, err := f.store.GetDesign(ctx, id)
			if err != nil || !reflect.DeepEqual(before, after) || !reflect.DeepEqual(history, f.history(t)) {
				t.Fatalf("override changed design or history despite rollback: %+v (%v)", after, err)
			}
			afterTask, err := f.store.GetTask(ctx, f.taskID)
			if err != nil || !reflect.DeepEqual(task, afterTask) {
				t.Fatalf("override changed task despite rollback: %+v (%v)", afterTask, err)
			}
			var count int
			if err := f.store.DB().QueryRow("SELECT count(*) FROM design_operator_overrides").Scan(&count); err != nil || count != 0 {
				t.Fatalf("rollback left %d audit receipts (%v)", count, err)
			}
			if _, err := f.store.DB().Exec("DROP TRIGGER reject_override"); err != nil {
				t.Fatal(err)
			}
			f.call(t, "designs", overrideRequest(id))
		})
	}
}

func TestApprovedDesignIfRequired_InvalidOperatorOverrideRefused(t *testing.T) {
	for _, probe := range []struct{ name, sql, want string }{
		{"stale_revision", `UPDATE designs SET updated_at='2026-01-01T00:00:00.000000000Z'`, "has no approved design review"},
		{"malformed_receipt", `UPDATE design_operator_overrides SET authority_rule='untrusted'`, "operator_override_evidence_invalid"},
		{"read_failure", `DROP TABLE design_operator_overrides`, "checking design approval evidence"},
	} {
		t.Run(probe.name, func(t *testing.T) {
			f := newDesignApprovalFixture(t)
			f.call(t, "designs", overrideRequest(overrideDraft(t, f)))
			f.call(t, "tasks", map[string]any{"action": "claim", "task_id": f.taskID, "agent_id": "implementer"})
			if _, err := f.store.DB().Exec(probe.sql); err != nil {
				t.Fatal(err)
			}
			_, err := f.request(t, "tasks", map[string]any{"action": "update", "id": f.taskID, "status": "in_progress"})
			if err == nil || (probe.name != "read_failure" && !strings.Contains(err.Error(), probe.want)) {
				t.Fatalf("expected invalid evidence refusal (%s): %v", probe.want, err)
			}
		})
	}
}

func TestTaskCompletion_RequiresDesignApprovalEvidence(t *testing.T) {
	f := newDesignApprovalFixture(t)
	f.call(t, "tasks", map[string]any{"action": "update", "id": f.taskID, "status": "todo", "design_cleared_by": "operator", "design_cleared_reason": "handoff"})
	f.approvedReviewAfterDraft(t)
	f.call(t, "tasks", map[string]any{"action": "claim", "task_id": f.taskID, "agent_id": "implementer"})
	f.assertProceeds(t)
	design, err := f.store.GetDesignByTaskID(context.Background(), f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.UpdateDesign(context.Background(), design.ID, model.UpdateDesign{Content: &design.Content}); err != nil {
		t.Fatal(err)
	}
	_, err = f.request(t, "tasks", map[string]any{"action": "complete", "task_id": f.taskID, "agent_id": "implementer", "summary": "attempt with superseded approval"})
	if err == nil || !strings.Contains(err.Error(), "no approved design review") {
		t.Fatalf("completion must refuse missing current design approval: %v", err)
	}
}

func (f *designApprovalFixture) approvedReviewAfterDraft(t *testing.T) {
	t.Helper()
	overrideDraft(t, f)
	f.approvedReview(t)
}
