package weftlocal

import (
	"encoding/json"
	"strings"
	"testing"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func pinnedSettlement(t *testing.T) (*taskAttestFixture, wire.LandSettlementRequest, string) {
	t.Helper()
	f := newTaskAttest(t)
	issued, err := f.submit(f.store, f.cmd)
	if err != nil {
		t.Fatal(err)
	}
	req := landSettlementRequest(f.taskID, strings.Repeat("c", 40), strings.Repeat("d", 40))
	req.Scope.Project = f.root
	req.PolicyDigest = strings.Repeat("e", 64)
	e := issued.Evidence
	req.Source = wire.GitLandSource{Repository: e.Review.Request.Repository, Ref: e.Attestation.Ref, BaseOID: e.Review.Base, HeadOID: e.Review.Commit}
	req.OwnerInput = mustMarshal(t, map[string]string{"task_id": f.taskID, "review_ref": issued.Row.ID})
	return f, req, issued.Row.ID
}

func TestLandPinnedSettlement(t *testing.T) {
	f, req, review := pinnedSettlement(t)
	before, err := f.store.GetTask(f.ctx, f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	// A later review cannot replace the one admitted before the Git write.
	if _, err := f.store.CreateReviewResult(f.ctx, model.CreateReviewResult{TaskID: f.taskID, ReviewType: "code", Verdict: "rejected", EvidenceJSON: "{}", FindingsJSON: "[]"}); err != nil {
		t.Fatal(err)
	}
	logs := landSettlementWorkLog(t, f.p, f.taskID)
	var id string
	for i := 0; i < 2; i++ {
		response, err := f.p.SettleLanding(f.ctx, req, "operator")
		if err != nil || response.Disposition != "applied" || response.Task != f.taskID || response.AuditRef == "" || i > 0 && response.AuditRef != id {
			t.Fatalf("settlement %d: %+v %v", i, response, err)
		}
		id = response.AuditRef
	}
	after, err := f.store.GetTask(f.ctx, f.taskID)
	if err != nil || after.Status != model.TaskStatusCompleted || !before.UpdatedAt.Equal(after.UpdatedAt) || !before.CompletedAt.Equal(*after.CompletedAt) {
		t.Fatalf("completion changed: %+v %v", after, err)
	}
	rows := landSettlementWorkLog(t, f.p, f.taskID)
	if len(rows) != len(logs)+1 {
		t.Fatalf("expected one new log, got %d", len(rows)-len(logs))
	}
	last := rows[len(rows)-1]
	if last.EventType != "progress" || last.AgentName != "operator" || last.ID != id || !json.Valid([]byte(last.Summary)) {
		t.Fatal(last)
	}
	for _, fact := range []string{req.OperationID, req.ItemKey, req.Scope.Repository, req.Source.Ref, req.Source.HeadOID, req.AppliedCommitOID, req.VerifiedTreeOID, req.PolicyDigest, f.cmd.RunID, review} {
		if !strings.Contains(last.Summary, fact) {
			t.Errorf("missing %s in %s", fact, last.Summary)
		}
	}
	req.VerifiedTreeOID = strings.Repeat("a", 40)
	requireLandFlag(t, f, req)
	if len(landSettlementWorkLog(t, f.p, f.taskID)) != len(rows) {
		t.Fatal("operation conflict added a second audit")
	}
}

func requireLandFlag(t *testing.T, f *taskAttestFixture, req wire.LandSettlementRequest) {
	t.Helper()
	response, err := f.p.SettleLanding(f.ctx, req, "operator")
	if err != nil || response.Disposition != "flagged" || response.Reason == "" || response.NextStep == "" || response.AuditRef != "" {
		t.Fatalf("expected flag without audit: %+v %v", response, err)
	}
}

func TestLandPinnedSettlementRefusesInvalidProof(t *testing.T) {
	f, req, _ := pinnedSettlement(t)
	before := landSettlementWorkLog(t, f.p, f.taskID)
	for _, input := range []string{
		`{"task_id":"` + f.taskID + `","review_ref":null}`,
		`{"task_id":"` + f.taskID + `","review_ref":"` + f.static.ID + `"}`,
		`{"review_ref":"other",` + string(req.OwnerInput[1:]),
		`{"extra":"field",` + string(req.OwnerInput[1:]),
	} {
		bad := req
		bad.OwnerInput = json.RawMessage(input)
		requireLandFlag(t, f, bad)
	}
	bad := req
	bad.Source.HeadOID = strings.Repeat("f", 40)
	requireLandFlag(t, f, bad)
	db := f.store.(*sqlite.SQLiteStore).DB()
	if _, err := db.ExecContext(f.ctx, `CREATE TRIGGER refuse_land_log AFTER INSERT ON work_logs BEGIN SELECT RAISE(ABORT,'injected audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	requireLandFlag(t, f, req)
	if _, err := db.ExecContext(f.ctx, "DROP TRIGGER refuse_land_log"); err != nil {
		t.Fatal(err)
	}
	if len(landSettlementWorkLog(t, f.p, f.taskID)) != len(before) {
		t.Fatal("failed settlement appended a log")
	}
	if _, err := f.store.CreateStatusTransition(f.ctx, model.CreateStatusTransition{TaskID: f.taskID, FromStatus: "in_progress", ToStatus: "completed", ChangedBy: "other"}); err != nil {
		t.Fatal(err)
	}
	requireLandFlag(t, f, req)
}

func TestLandPinnedSettlementRechecksDependency(t *testing.T) {
	f, req, _ := pinnedSettlement(t)
	task, err := f.store.GetTask(f.ctx, f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	blocker, err := f.store.CreateTask(f.ctx, model.CreateTask{Title: "new blocker", ProjectID: task.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateTaskDependency(f.ctx, model.CreateTaskDependency{TaskID: f.taskID, DependsOnTaskID: blocker.ID}); err != nil {
		t.Fatal(err)
	}
	requireLandFlag(t, f, req)
}

func TestLandPinnedSettlementNeverReclaims(t *testing.T) {
	f, req, _ := pinnedSettlement(t)
	if _, err := f.p.services.entity.Tasks.TransitionTask(f.ctx, f.taskID, service.TaskTransitionCommand{Status: model.TaskStatusTodo, Force: true, ChangedBy: "operator", Reason: "reopened"}); err != nil {
		t.Fatal(err)
	}
	requireLandFlag(t, f, req)
	task, err := f.store.GetTask(f.ctx, f.taskID)
	if err != nil || task.Status != model.TaskStatusTodo || task.ClaimedBy != "" {
		t.Fatalf("reclaimed reopened task %+v %v", task, err)
	}
}

func TestLandLegacyTaskOnlySettlementUnchanged(t *testing.T) {
	f, req, _ := pinnedSettlement(t)
	req.OwnerInput = mustMarshal(t, map[string]string{"task_id": f.taskID})
	result, err := f.p.SettleLanding(f.ctx, req, "operator")
	if err != nil || result.Disposition != "flagged" || result.Reason != "flag-audit-unconfirmed" {
		t.Fatalf("legacy completion refusal: %+v %v", result, err)
	}
	req.OwnerInput = nil
	result, err = f.p.SettleLanding(f.ctx, req, "operator")
	if err != nil || result.Disposition != "skipped" || result.Reason != "no-task-named" {
		t.Fatalf("unnamed: %+v %v", result, err)
	}
	logs, err := f.store.ListWorkLogs(f.ctx, storage.WorkLogFilter{TaskID: f.taskID})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range logs {
		if strings.Contains(row.Summary, req.AppliedCommitOID) {
			t.Fatalf("legacy path added reconciliation %v", row)
		}
	}
}
