package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestRecordGateEvaluation(t *testing.T) {
	ctx := context.Background()
	svc, store := newPluginTestTaskService(t)
	project := createProjectForPluginTasks(t, store)
	task, err := svc.Create(ctx, model.CreateTask{ProjectID: project, Title: "audit"})
	if err != nil {
		t.Fatal(err)
	}
	before, err := svc.Claim(ctx, task.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.CreateTaskProgress(ctx, model.CreateTaskProgress{TaskID: task.ID, Percentage: 37, Notes: "working"})
	if err != nil {
		t.Fatal(err)
	}
	rec := executor.GateEvaluationRecord{TaskID: task.ID, GateName: "check", SchemaVersion: 1, EvaluationID: "evaluation-1", Outcome: "unavailable", PolicyAction: "escalate", UnavailableReason: "transport_failure", UnavailabilityClass: "unavailable"}
	if err := svc.RecordGateEvaluation(ctx, task.ID, "wrong", rec); err == nil {
		t.Fatal("wrong owner accepted")
	}
	if err := svc.RecordGateEvaluation(ctx, task.ID, "owner", rec); err != nil {
		t.Fatal(err)
	}
	after, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != before.Status || after.ClaimedBy != before.ClaimedBy || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("audit mutated task: %+v", after)
	}
	rows, err := store.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[1].Percentage != 37 {
		t.Fatalf("rows %+v", rows)
	}
	var got struct {
		Kind   string
		Record executor.GateEvaluationRecord
	}
	if err := json.Unmarshal([]byte(rows[1].Notes), &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != "gate_evaluation" || got.Record.Outcome != "unavailable" || got.Record.PolicyAction != "escalate" || got.Record.UnavailabilityClass != "unavailable" {
		t.Fatalf("audit %+v", got)
	}
}

func TestGateEvaluationRejectsEmptyTaskIdentity(t *testing.T) {
	svc, _ := newPluginTestTaskService(t)
	err := svc.RecordGateEvaluation(context.Background(), "", "owner", executor.GateEvaluationRecord{GateName: "check"})
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("empty gate task identity bypassed validation: %v", err)
	}
}

func TestRecordGateRejectionReason(t *testing.T) {
	ctx := t.Context()
	svc, store := newPluginTestTaskService(t)
	task, err := svc.Create(ctx, model.CreateTask{ProjectID: createProjectForPluginTasks(t, store), Title: "reason audit"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Claim(ctx, task.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	record := executor.GateEvaluationRecord{TaskID: task.ID, GateName: "check", SchemaVersion: 1, EvaluationID: "reason-audit", Outcome: "rejected", GateReason: "missing evidence"}
	if err := svc.RecordGateEvaluation(ctx, task.ID, "owner", record); err != nil {
		t.Fatal(err)
	}
	history, err := svc.ListGateEvaluations(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Records) != 1 || history.Records[0].GateReason != record.GateReason || len(history.Records[0].Violations) != 0 {
		t.Fatalf("stored verdict lost reason or gained violations: %+v", history)
	}
}
