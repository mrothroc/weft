package service

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type gateAuditReadStore struct {
	storage.Store
	rows []model.TaskProgress
	err  error
}

func (s *gateAuditReadStore) GetTask(_ context.Context, id string) (*model.Task, error) {
	if id != "task" {
		return nil, model.ErrNotFound
	}
	return &model.Task{ID: id}, nil
}
func (s *gateAuditReadStore) ListTaskProgress(ctx context.Context, f storage.TaskProgressFilter) ([]model.TaskProgress, error) {
	if f.TaskID != "task" || f.Limit != 0 || f.Offset != 0 {
		return nil, errors.New("wrong task or premature paging")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.rows, s.err
}

func TestListGateEvaluations(t *testing.T) {
	stamp := time.Date(2026, 10, 1, 2, 3, 4, 0, time.UTC)
	store := &gateAuditReadStore{rows: []model.TaskProgress{
		{ID: "note", Notes: "ordinary progress"},
		{ID: "other", Notes: `{"kind":"other","record":{}}`},
		{ID: "audit", LoggedAt: stamp, Notes: `{"kind":"gate_evaluation","record":{"schema_version":1,"evaluation_id":"eval","task_id":"task","engine":"codex","model":"model-a","gate_name":"verification","outcome":"unavailable","unavailability_class":"unresolved","attempt":2,"policy_action":"escalate","unavailable_reason":"not_registered","diagnostic":"missing gate","from_state":"working","to_state":"done","violations":[{"description":"missing check","severity":"HIGH","type":"availability"}]}}`},
		{ID: "legacy", LoggedAt: stamp, Notes: `{"kind":"gate_evaluation","record":{"gate_name":"legacy"}}`},
	}}
	svc := NewTaskService(DepsFromFullStore(store))
	got, err := svc.ListGateEvaluations(context.Background(), "task")
	if err != nil {
		t.Fatal(err)
	}
	want := executor.GateEvaluationRecord{SchemaVersion: 1, EvaluationID: "eval", TaskID: "task", Engine: "codex", Model: "model-a", GateName: "verification", Outcome: "unavailable", UnavailabilityClass: "unresolved", Attempt: 2, PolicyAction: "escalate", UnavailableReason: "not_registered", Diagnostic: "missing gate", FromState: "working", ToState: "done"}
	if !got.Configured || len(got.Records) != 2 {
		t.Fatalf("audit = %+v", got)
	}
	want.Violations = []gate.Violation{{Description: "missing check", Severity: "HIGH", Type: "availability"}}
	if !reflect.DeepEqual(got.Records[0].GateEvaluationRecord, want) || got.Records[0].ProgressID != "audit" || !got.Records[0].LoggedAt.Equal(stamp) {
		t.Fatalf("record = %+v", got.Records[0])
	}
	if got.Records[1].ProgressID != "legacy" || got.Records[1].Engine != "" || got.Records[1].Outcome != "" || got.Records[1].GateReason != "" {
		t.Fatalf("legacy record fabricated or reordered: %+v", got.Records[1])
	}
	store.rows = nil
	got, err = svc.ListGateEvaluations(context.Background(), "task")
	if err != nil || !got.Configured || len(got.Records) != 0 {
		t.Fatalf("empty = %+v, %v", got, err)
	}
	svc.deps.Audit.Progress = nil
	got, err = svc.ListGateEvaluations(context.Background(), "task")
	if err != nil || got.Configured {
		t.Fatalf("unconfigured = %+v, %v", got, err)
	}
	if _, err = svc.ListGateEvaluations(context.Background(), "missing"); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("missing task: %v", err)
	}
}

func TestListGateEvaluationsErrors(t *testing.T) {
	for _, record := range []string{`null`, `[]`, `"text"`, `{"attempt":"bad"}`, `{"error_class":42}`, `{"diagnostic":[]}`, `{"task_id":"other"}`, `{"schema_version":2}`} {
		t.Run(record, func(t *testing.T) {
			store := &gateAuditReadStore{rows: []model.TaskProgress{{ID: "bad-row", Notes: `{"kind":"gate_evaluation","record":` + record + `}`}}}
			_, err := NewTaskService(DepsFromFullStore(store)).ListGateEvaluations(context.Background(), "task")
			if err == nil || !strings.Contains(err.Error(), "bad-row") {
				t.Fatalf("corrupt record error = %v", err)
			}
		})
	}
	store := &gateAuditReadStore{err: errors.New("read failed")}
	svc := NewTaskService(DepsFromFullStore(store))
	if _, err := svc.ListGateEvaluations(context.Background(), "task"); !errors.Is(err, store.err) {
		t.Fatalf("store error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.ListGateEvaluations(ctx, "task"); !errors.Is(err, context.Canceled) {
		t.Fatalf("context error = %v", err)
	}
}

func TestListGateEvaluationsErrorOutcome(t *testing.T) {
	store := &gateAuditReadStore{rows: []model.TaskProgress{{ID: "error-row", Notes: `{"kind":"gate_evaluation","record":{"task_id":"task","outcome":"error","error_class":"malformed_evidence","diagnostic":"script_path required","passed":false}}`}}}
	got, err := NewTaskService(DepsFromFullStore(store)).ListGateEvaluations(context.Background(), "task")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Records) != 1 {
		t.Fatalf("rows=%v", got.Records)
	}
	raw, _ := json.Marshal(got.Records[0])
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	if fields["error_class"] != "malformed_evidence" || fields["diagnostic"] != "script_path required" || fields["outcome"] != "error" || fields["passed"] != false {
		t.Fatalf("error fields lost: %s", raw)
	}
}
