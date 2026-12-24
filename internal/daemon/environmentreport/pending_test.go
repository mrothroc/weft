package environmentreport

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/redaction"
)

type pendingEscalationStub []*escalation.Escalation

func (s pendingEscalationStub) ListPendingEscalations(context.Context) ([]*escalation.Escalation, error) {
	return s, nil
}

func TestPendingInboxSeparatesEnvironmentProblems(t *testing.T) {
	for _, key := range redaction.EnvKeys() {
		t.Setenv(key, "")
	}
	t.Setenv("WEFT_API_TOKEN", "synthetic-secret-canary")
	binding := plugin.ComponentBinding{Component: "daemon", Owner: "local", Capabilities: []plugin.CapabilityDecl{{Name: daemonproto.CapabilityEnvironmentProblems}}}
	invoke := func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != daemonproto.MethodEnvironmentProblems {
			return nil, errors.New("unexpected method")
		}
		p, err := daemonproto.DecodeEnvironmentProblemsParams(raw)
		if err != nil {
			return nil, err
		}
		return json.Marshal(daemonproto.EnvironmentProblemsResult{
			EnvironmentProblemsParams: p,
			Items: []daemonproto.EnvironmentProblemRow{{
				Source: "worker", RunID: "run-1", Attempt: 1, ExecutionID: "exec", Generation: "1",
				ProjectID: "project", TaskID: "task-1", OccurredAt: "2026-12-01T00:00:00.000000000Z",
				Kind: "credential", Detail: "missing synthetic-secret-canary", Pending: true,
			}},
		})
	}
	reader := NewReader(binding, "/root", "ns", func(string) error { return nil }, invoke)
	report, err := escalation.NewPendingReader(pendingEscalationStub{{
		ID: "esc-1", TaskID: "task-1", Question: "Proceed?", CreatedAt: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC),
	}}, nil, nil).WithEnvironmentProblems(PendingSource{Reader: reader}).Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if report.Count != 1 || len(report.Escalations) != 1 {
		t.Fatalf("environment problems entered human escalations: %+v", report)
	}
	if len(report.EnvironmentProblems) != 1 {
		t.Fatalf("environment problem section missing: %+v", report)
	}
	row := report.EnvironmentProblems[0]
	if row.Kind != "credential" || row.RunID != "run-1" || row.TaskID != "task-1" || strings.Contains(row.Detail, "synthetic-secret-canary") {
		t.Fatalf("invalid environment problem projection: %+v", row)
	}
}

func TestPendingInboxUnsupportedAndFailedRead(t *testing.T) {
	oldBinding := plugin.ComponentBinding{Component: "daemon", Owner: "local"}
	old := NewReader(oldBinding, "/root", "ns", func(string) error { return nil }, nil)
	report, err := escalation.NewPendingReader(pendingEscalationStub{}, nil, nil).WithEnvironmentProblems(PendingSource{Reader: old}).Read(t.Context())
	if err != nil || report.EnvironmentProblems != nil {
		t.Fatalf("unsupported provider changed inbox: %+v %v", report, err)
	}

	brokenBinding := plugin.ComponentBinding{Component: "daemon", Owner: "local", Capabilities: []plugin.CapabilityDecl{{Name: daemonproto.CapabilityEnvironmentProblems}}}
	broken := NewReader(brokenBinding, "/root", "ns", func(string) error { return nil }, func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return nil, errors.New("read failed")
	})
	if _, err = escalation.NewPendingReader(pendingEscalationStub{}, nil, nil).WithEnvironmentProblems(PendingSource{Reader: broken}).Read(t.Context()); err == nil {
		t.Fatal("supported provider read failure became absence")
	}
}
