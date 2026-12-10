package mcp_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/provenance"
)

type observationWorkerRows []mcp.ListedWorkerRow

func (rows observationWorkerRows) ListRows(context.Context) ([]mcp.ListedWorkerRow, error) {
	return rows, nil
}

func (rows observationWorkerRows) ListWorkers(context.Context) ([]mcp.WorkerInfo, error) {
	panic("execution view must use the source-tagged rows")
}

type observationEscalations struct {
	escalation.EscalationProvider
}

func (observationEscalations) ListPendingEscalations(context.Context) ([]*escalation.Escalation, error) {
	return []*escalation.Escalation{{ID: "pending"}}, nil
}

func TestWorkerListExecutionParity(t *testing.T) {
	heartbeat := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	rows := observationWorkerRows{
		{Info: mcp.WorkerInfo{WorkerID: "local-live", Status: "alive", Source: "local"}},
		{Info: mcp.WorkerInfo{WorkerID: "local-dead", Status: "dead", Source: "local"}},
		{Source: mcp.SourceConfigured, Executor: &mcp.ExecutorSummary{Name: "second", Adapter: "fixture", Model: "fixture-model"}},
		{Source: mcp.SourceConfigured, Executor: &mcp.ExecutorSummary{Name: "first", Adapter: "fixture"}},
		{Info: mcp.WorkerInfo{WorkerID: "fleet", Status: "idle", Source: "remote", Engines: []string{"first"}, Labels: map[string]string{"location": "remote"}, LastHeartbeat: &heartbeat}},
	}
	deps := mcp.DaemonToolDeps{WorkerLister: rows}
	const want = `{"workers":[{"worker_id":"local-live","status":"alive","source":"local"},{"worker_id":"local-dead","status":"dead","source":"local"},{"worker_id":"fleet","engines":["first"],"labels":{"location":"remote"},"status":"idle","source":"remote","last_heartbeat":"2026-01-02T03:04:05Z"}],"count":3,"live_count":2,"configured_executors":[{"name":"second","adapter":"fixture","model":"fixture-model"},{"name":"first","adapter":"fixture"}]}`
	assertObservationJSON(t, daemonResultText(t, callDaemonTool(t, mcp.NewWorkerToolWithDeps(nil, deps, nil), map[string]any{"action": "list", "view": "execution"})), want)
}

func TestWorkerListRegistryParity(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "fixture", Adapter: "test", Model: "fixture-model", MaxConcurrent: 1}})
	if err := reg.AcquireSlot("fixture"); err != nil {
		t.Fatal(err)
	}
	reporter := &daemonProvenanceReporter{owner: "fixture-policy", rows: []provenance.ProvenanceStatus{{ActiveSessionID: "session", PrimerStatus: provenance.PrimerStatusOK}}}
	deps := mcp.DaemonToolDeps{ProjectRoot: "/fixture", ProvenanceReporter: reporter, EscalationProvider: observationEscalations{}}
	const want = `{"executors":[{"name":"fixture","adapter":"test","model":"fixture-model","max_concurrent":1,"active_sessions":1,"available":0}],"at_capacity":true,"total_executors":1,"escalated_tasks":1,"escalation_message":"Pending escalations need human attention. Use worker action=escalations for details.","active_work_sessions":[{"active_session_id":"session","primer_status":"ok"}],"policy_owner":"fixture-policy"}`
	assertObservationJSON(t, daemonResultText(t, callDaemonTool(t, mcp.NewWorkerToolWithDeps(reg, deps, nil), map[string]any{"action": "list", "view": "registry"})), want)
}

func assertObservationJSON(t *testing.T, got, want string) {
	t.Helper()
	var actual, expected any
	if err := json.Unmarshal([]byte(got), &actual); err != nil {
		t.Fatalf("decode response %q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}

// The execution and registry views cannot filter by worker, so a worker_id
// they would have to apply is refused. An empty worker_id applies no filter,
// exactly as on the roster view, and must not be refused.
func TestWorkerListViewWorkerIDFilter(t *testing.T) {
	deps := mcp.DaemonToolDeps{WorkerLister: observationWorkerRows{{Info: mcp.WorkerInfo{WorkerID: "local-live", Status: "alive", Source: "local"}}}}
	const want = `{"workers":[{"worker_id":"local-live","status":"alive","source":"local"}],"count":1,"live_count":1,"configured_executors":[]}`
	for _, tc := range []struct {
		name     string
		workerID any
		refused  bool
	}{
		{name: "empty applies no filter", workerID: "", refused: false},
		{name: "named worker refused", workerID: "local-live", refused: true},
		{name: "non-string refused", workerID: 7.0, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := callDaemonTool(t, mcp.NewWorkerToolWithDeps(nil, deps, nil), map[string]any{"action": "list", "view": "execution", "worker_id": tc.workerID})
			text := daemonResultText(t, result)
			if tc.refused {
				if !result.IsError || !strings.Contains(text, "worker_id is only supported by the roster view") {
					t.Fatalf("worker_id %v: want the roster-only refusal, got error=%v %s", tc.workerID, result.IsError, text)
				}
				return
			}
			if result.IsError {
				t.Fatalf("empty worker_id refused: %s", text)
			}
			assertObservationJSON(t, text, want)
		})
	}
}
