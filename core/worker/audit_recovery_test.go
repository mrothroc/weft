package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

func auditLogs(t *testing.T) *lockedReportLogs {
	t.Helper()
	logs := &lockedReportLogs{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return logs
}

func auditLogRecords(t *testing.T, logs *lockedReportLogs, message string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.text()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record["msg"] == message {
			records = append(records, record)
		}
	}
	return records
}

func assertAuditLog(t *testing.T, logs *lockedReportLogs, taskID, cause string) map[string]any {
	t.Helper()
	var matches []map[string]any
	for _, r := range auditLogRecords(t, logs, "gate evaluation audit refused") {
		if r["task_id"] == taskID {
			matches = append(matches, r)
		}
	}
	all := auditLogRecords(t, logs, "gate evaluation audit refused")
	if len(all) == 0 {
		t.Fatal("audit refusal missing WARN record")
	}
	if len(matches) != 1 {
		t.Fatalf("audit refusal task_id mismatch: %v", all)
	}
	r := matches[0]
	if r["level"] != "WARN" && r["level"] != "ERROR" {
		t.Fatalf("audit refusal level below WARN: %v", r)
	}
	reason, ok := r["reason"].(string)
	if !ok || !strings.Contains(reason, cause) {
		t.Fatalf("audit refusal reason missing refusal cause: %v", r)
	}
	return r
}

func TestWorkerAuditRefusalLogged(t *testing.T) {
	for _, loss := range []bool{false, true} {
		t.Run(fmt.Sprint(loss), func(t *testing.T) {
			logs := auditLogs(t)
			cause := error(errors.New("audit store unavailable: owner mismatch"))
			if loss {
				cause = &executor.LeaseLostError{Loss: executor.LeaseLoss{TaskID: "item-a", ExecutionID: "execution-a", Lease: executor.LeaseRef{Token: "private-bearer"}, Reason: executor.LeaseLossOwnerMismatch}, Err: errors.New("private-bearer")}
			}
			audit := &executor.GateEvaluationRecoveryError{Err: cause}
			loop := &WorkerLoop{}
			hooks := 0
			loop.SetTerminalReportRefusedHook(func(string, executor.TerminalReportError) error { hooks++; return errors.New("unexpected hook") })
			before := GlobalWorkerMetrics.TerminalReportRefusedTotal.Load()
			if err := loop.observeTerminalReport("item-a", fmt.Errorf("outer: %w", audit)); err != nil {
				t.Fatal(err)
			}
			r := assertAuditLog(t, logs, "item-a", cause.Error())
			if loss {
				if r["loss_reason"] != "owner_mismatch" || r["execution_id"] != "execution-a" {
					t.Fatalf("audit lost structured metadata: %v", r)
				}
			} else if r["loss_reason"] != nil || r["execution_id"] != nil {
				t.Fatalf("non-loss audit fabricated loss metadata: %v", r)
			}
			if strings.Contains(logs.text(), "private-bearer") || strings.Contains(logs.text(), "Details") {
				t.Fatal("audit log exposed bearer or wire details")
			}
			if hooks != 0 || GlobalWorkerMetrics.TerminalReportRefusedTotal.Load() != before {
				t.Fatal("audit refusal invoked terminal hook or metric")
			}
		})
	}
}

func TestWorkerAuditRefusalTerminalPrecedence(t *testing.T) {
	logs := auditLogs(t)
	loop := &WorkerLoop{}
	stop := errors.New("hook stop")
	hooks := 0
	loop.SetTerminalReportRefusedHook(func(id string, r executor.TerminalReportError) error {
		hooks++
		if id != "item-a" || r.Report != executor.TerminalReportFail {
			t.Error("terminal hook identity changed")
		}
		return stop
	})
	before := GlobalWorkerMetrics.TerminalReportRefusedTotal.Load()
	refusal := &executor.TerminalReportError{Report: executor.TerminalReportFail, Err: &executor.GateEvaluationRecoveryError{Err: errors.New("audit denied")}}
	if err := loop.observeTerminalReport("item-a", refusal); err != stop {
		t.Fatalf("terminal hook result changed: %v", err)
	}
	if hooks != 1 || GlobalWorkerMetrics.TerminalReportRefusedTotal.Load() != before+1 {
		t.Fatal("terminal hook or counter changed")
	}
	records := auditLogRecords(t, logs, "terminal report refused")
	if len(records) != 1 || records[0]["level"] != "ERROR" || len(auditLogRecords(t, logs, "gate evaluation audit refused")) != 0 {
		t.Fatal("terminal refusal lost precedence")
	}
	for _, err := range []error{nil, errors.New("ordinary error")} {
		if got := loop.observeTerminalReport("item-a", err); got != nil {
			t.Fatal(got)
		}
	}
	if len(auditLogRecords(t, logs, "gate evaluation audit refused")) != 0 {
		t.Fatal("ordinary error acquired audit log")
	}
}

func TestWorkerAuditRecoveryMissingRecorder(t *testing.T) {
	b := &auditRecoveryBackend{claim: "owner"}
	w, lease, p, cp, _ := auditLoop(t, false, b, withoutAudit{TaskSource: b, WorkflowStateReporter: b}, "unavailable", nil)
	err := w.runTask(context.Background(), lease)
	var audit *executor.GateEvaluationRecoveryError
	if !errors.As(err, &audit) || errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("missing recorder lost ADR recovery: %v", err)
	}
	if b.writes != 0 || len(b.failCalls)+len(b.completeCalls)+len(b.escalateCalls) != 0 || p.cleanedUp != 0 || cp.deleteCount != 0 || cp.get(lease.TaskID) == nil {
		t.Fatal("audit recovery advanced or wrote after refusal")
	}
}

func TestWorkerAuditRecoveryNonLossOutcome(t *testing.T) {
	for _, kind := range []string{"store", "internal", "unconfirmed"} {
		t.Run(kind, func(t *testing.T) {
			cause := error(errors.New("audit store unavailable"))
			if kind == "internal" {
				cause = &transport.ProtocolError{Code: "INTERNAL", Message: "gate evaluation owner mismatch: forbidden"}
			}
			b := &auditRecoveryBackend{claim: "owner", writeErr: cause, commitBeforeError: kind == "unconfirmed"}
			w, lease, p, cp, _ := auditLoop(t, false, b, b, "unavailable", nil)
			before := *cp.get(lease.TaskID)
			err := w.runTask(context.Background(), lease)
			var audit *executor.GateEvaluationRecoveryError
			if !errors.As(err, &audit) || !errors.Is(err, cause) || errors.Is(err, executor.ErrLeaseLost) {
				t.Fatalf("non-loss audit lost ADR recovery: %v", err)
			}
			if b.writes != 1 || len(b.failCalls)+len(b.completeCalls)+len(b.escalateCalls) != 0 || p.cleanedUp != 0 || cp.deleteCount != 0 || !reflect.DeepEqual(cp.get(lease.TaskID), &before) {
				t.Fatal("audit recovery advanced or wrote after refusal")
			}
			if kind == "unconfirmed" && len(b.records) != 1 {
				t.Fatal("unconfirmed audit was replayed or lost")
			}
		})
	}
}
