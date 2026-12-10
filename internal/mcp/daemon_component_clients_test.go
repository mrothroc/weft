package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/daemonproto"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

// fakeInvoke records the last (method, params) and returns a canned result/err.
type fakeInvoke struct {
	gotMethod string
	gotParams json.RawMessage
	result    json.RawMessage
	err       error
}

func (f *fakeInvoke) invoke(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	f.gotMethod = method
	f.gotParams = params
	return f.result, f.err
}

func decodeParams(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode params: %v (raw=%s)", err, raw)
	}
	return m
}

func TestProtocolEnqueuer_SubmitTask(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"run_contract_version":1,"admission_key":"key","run_admission":{"run_id":"run","dispatched_at":"2026-10-01T00:00:00Z","placement":"pool"},"status":"accepted"}`)}
	e := NewProtocolEnqueuer(f.invoke, func() []string { return []string{"claude", "codex"} })

	if err := e.SubmitTask(context.Background(), EnqueueRequest{TaskID: "t1", RequiredEngine: "codex", Contract: coreproto.EnqueueContract{ExecutionTimeout: "30m"}, AdmissionKey: "key", Run: executor.RunAdmission{RunID: "run", DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Placement: "pool"}}); err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}
	if f.gotMethod != daemonMethodEnqueue {
		t.Fatalf("method = %q, want %q", f.gotMethod, daemonMethodEnqueue)
	}
	p := decodeParams(t, f.gotParams)
	if _, ok := p["request"]; !ok {
		t.Fatalf("params missing request key: %s", f.gotParams)
	}
	execs, ok := p["available_executors"].([]any)
	if !ok || len(execs) != 2 {
		t.Fatalf("available_executors = %v, want 2 entries", p["available_executors"])
	}
}

func TestProtocolEnqueuer_PropagatesError(t *testing.T) {
	f := &fakeInvoke{err: errors.New("boom")}
	e := NewProtocolEnqueuer(f.invoke, nil)
	if err := e.SubmitTask(context.Background(), EnqueueRequest{TaskID: "t1", RequiredEngine: "codex", Contract: coreproto.EnqueueContract{ExecutionTimeout: "30m"}, AdmissionKey: "key", Run: executor.RunAdmission{RunID: "run", DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Placement: "pool"}}); err == nil {
		t.Fatal("expected error, got nil")
	}
}

func TestProtocolWorkerQuerier_ListWorkers(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"workers":[{"worker_id":"w1","status":"idle","source":"cloud"}],"count":1}`)}
	q := NewProtocolWorkerQuerier(f.invoke)
	workers, err := q.ListWorkers(context.Background())
	if err != nil {
		t.Fatalf("ListWorkers: %v", err)
	}
	if f.gotMethod != daemonMethodWorkers {
		t.Fatalf("method = %q, want %q", f.gotMethod, daemonMethodWorkers)
	}
	if len(workers) != 1 || workers[0].WorkerID != "w1" {
		t.Fatalf("workers = %+v", workers)
	}
}

func TestProtocolWorkerQuerier_ListQueuedTasks(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"tasks":[{"task_id":"t1"}],"count":1}`)}
	q := NewProtocolWorkerQuerier(f.invoke)
	tasks, err := q.ListQueuedTasks(context.Background())
	if err != nil {
		t.Fatalf("ListQueuedTasks: %v", err)
	}
	if f.gotMethod != daemonMethodQueue {
		t.Fatalf("method = %q, want %q", f.gotMethod, daemonMethodQueue)
	}
	if len(tasks) != 1 || tasks[0].TaskID != "t1" {
		t.Fatalf("tasks = %+v", tasks)
	}
}

func TestProtocolWorkerQuerier_CancelForcesTrue(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"task_id":"t1","status":"cancelled"}`)}
	q := NewProtocolWorkerQuerier(f.invoke)
	if err := q.CancelTask(context.Background(), "t1"); err != nil {
		t.Fatalf("CancelTask: %v", err)
	}
	if f.gotMethod != daemonMethodCancel {
		t.Fatalf("method = %q, want %q", f.gotMethod, daemonMethodCancel)
	}
	p := decodeParams(t, f.gotParams)
	if p["task_id"] != "t1" {
		t.Fatalf("task_id = %v", p["task_id"])
	}
	if force, _ := p["force"].(bool); !force {
		t.Fatalf("force = %v, want true", p["force"])
	}
}

func TestProtocolWorkerQuerier_Requeue(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"task_id":"t1","status":"queued"}`)}
	q := NewProtocolWorkerQuerier(f.invoke)
	if err := q.RequeueTask(context.Background(), "t1"); err != nil {
		t.Fatalf("RequeueTask: %v", err)
	}
	if f.gotMethod != daemonMethodRequeue {
		t.Fatalf("method = %q, want %q", f.gotMethod, daemonMethodRequeue)
	}
	p := decodeParams(t, f.gotParams)
	if p["task_id"] != "t1" {
		t.Fatalf("task_id = %v", p["task_id"])
	}
}

func TestProtocolTaskStatusQuerier_GetTaskStatus(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"task_id":"t1","status":"completed","output":"done"}`)}
	q := NewProtocolTaskStatusQuerier(f.invoke)
	res, err := q.GetTaskStatus(context.Background(), "t1")
	if err != nil {
		t.Fatalf("GetTaskStatus: %v", err)
	}
	if f.gotMethod != daemonMethodStatus {
		t.Fatalf("method = %q, want %q", f.gotMethod, daemonMethodStatus)
	}
	p := decodeParams(t, f.gotParams)
	if p["task_id"] != "t1" {
		t.Fatalf("task_id = %v", p["task_id"])
	}
	if res.Status != "completed" || res.Output != "done" {
		t.Fatalf("result = %+v", res)
	}
}

func TestProtocolMetricsQuerier_GetOmegaMetrics(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"engine":"omega","value":1}`)}
	q := NewProtocolMetricsQuerier(f.invoke)

	// Zero time -> no "since" key.
	raw, err := q.GetOmegaMetrics(context.Background(), time.Time{})
	if err != nil {
		t.Fatalf("GetOmegaMetrics: %v", err)
	}
	if f.gotMethod != daemonMethodMetrics {
		t.Fatalf("method = %q, want %q", f.gotMethod, daemonMethodMetrics)
	}
	if _, ok := decodeParams(t, f.gotParams)["since"]; ok {
		t.Fatalf("did not expect since key for zero time: %s", f.gotParams)
	}
	if string(raw) != `{"engine":"omega","value":1}` {
		t.Fatalf("raw = %s", raw)
	}

	// Non-zero time -> "since" key present.
	if _, err := q.GetOmegaMetrics(context.Background(), time.Now()); err != nil {
		t.Fatalf("GetOmegaMetrics (since): %v", err)
	}
	if _, ok := decodeParams(t, f.gotParams)["since"]; !ok {
		t.Fatalf("expected since key for non-zero time: %s", f.gotParams)
	}
}

func TestProtocolMetricsQuerier_ListGateEvaluations(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"task_id":"t1","gate_evaluations":[{"gate_name":"g","attempt":1,"passed":true,"violation_count":0}]}`)}
	q := NewProtocolMetricsQuerier(f.invoke)
	evals, err := q.ListGateEvaluations(context.Background(), "t1")
	if err != nil {
		t.Fatalf("ListGateEvaluations: %v", err)
	}
	if f.gotMethod != daemonMethodGateEvaluations {
		t.Fatalf("method = %q, want %q", f.gotMethod, daemonMethodGateEvaluations)
	}
	if len(evals) != 1 || evals[0].GateName != "g" || !evals[0].Passed {
		t.Fatalf("evals = %+v", evals)
	}
}

func TestTaskStatusGateReason(t *testing.T) {
	status := &fakeInvoke{result: json.RawMessage(`{"task_id":"t1","status":"failed"}`)}
	gates := &fakeInvoke{result: json.RawMessage(`{"gate_evaluations":[
		{"gate_name":"design_review","attempt":1,"passed":false,"violation_count":0,"gate_reason":"design needs a threat model"},
		{"gate_name":"design_review","attempt":2,"passed":false,"violation_count":0,"gate_reason":""},
		{"gate_name":"design_review","attempt":3,"passed":false,"violation_count":0}
	]}`)}
	result, err := ReadTaskExecutionSnapshot(t.Context(), "t1", executor.VerbosityQuiet, NewProtocolTaskStatusQuerier(status.invoke), NewProtocolMetricsQuerier(gates.invoke))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		GateEvaluations []map[string]json.RawMessage `json:"gate_evaluations"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if len(response.GateEvaluations) != 3 {
		t.Fatalf("expected three evaluations in task status: %s", raw)
	}
	if got := string(response.GateEvaluations[0]["gate_reason"]); got != `"design needs a threat model"` {
		t.Fatalf("task status gate_reason = %q, want %q", got, `"design needs a threat model"`)
	}
	for i, row := range response.GateEvaluations[1:] {
		if value, exists := row["gate_reason"]; exists {
			t.Fatalf("evaluation %d emitted an empty gate_reason: %s", i+2, value)
		}
	}
	t.Log("task status preserved gate_reason=\"design needs a threat model\" and omitted the empty and absent reasons")
}

func TestProtocolModelValidator_Available(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"models":["a","b"],"available":true}`)}
	v := NewProtocolModelValidator(f.invoke)
	models, err := v.ListAvailableModels(context.Background())
	if err != nil {
		t.Fatalf("ListAvailableModels: %v", err)
	}
	if f.gotMethod != daemonMethodModels {
		t.Fatalf("method = %q, want %q", f.gotMethod, daemonMethodModels)
	}
	if len(models) != 2 {
		t.Fatalf("models = %v", models)
	}
}

func TestProtocolModelValidator_Unavailable(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"models":[],"available":false}`)}
	v := NewProtocolModelValidator(f.invoke)
	_, err := v.ListAvailableModels(context.Background())
	if !errors.Is(err, ErrModelValidationUnavailable) {
		t.Fatalf("err = %v, want ErrModelValidationUnavailable", err)
	}
}

func TestProtocolModelValidator_PropagatesError(t *testing.T) {
	f := &fakeInvoke{err: errors.New("boom")}
	v := NewProtocolModelValidator(f.invoke)
	if _, err := v.ListAvailableModels(context.Background()); err == nil {
		t.Fatal("expected error, got nil")
	}
}

func TestProtocolCostsQuerier_GetCostsSummary(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"group_by":"executor","executors":[{"executor_name":"claude"}]}`)}
	q := NewProtocolCostsQuerier(f.invoke)

	// Explicit group_by + group_id + non-zero since.
	raw, err := q.GetCostsSummary(context.Background(), "release", "rel-1", time.Now())
	if err != nil {
		t.Fatalf("GetCostsSummary: %v", err)
	}
	if f.gotMethod != daemonMethodCosts {
		t.Fatalf("method = %q, want %q", f.gotMethod, daemonMethodCosts)
	}
	p := decodeParams(t, f.gotParams)
	if p["group_by"] != "release" {
		t.Fatalf("group_by = %v, want release", p["group_by"])
	}
	if p["group_id"] != "rel-1" {
		t.Fatalf("group_id = %v, want rel-1", p["group_id"])
	}
	// since_unix_nanos must be a positive integer for a non-zero since.
	if n, _ := p["since_unix_nanos"].(float64); n <= 0 {
		t.Fatalf("since_unix_nanos = %v, want > 0", p["since_unix_nanos"])
	}
	if string(raw) != `{"group_by":"executor","executors":[{"executor_name":"claude"}]}` {
		t.Fatalf("raw = %s", raw)
	}
}

func TestProtocolCostsQuerier_ZeroSinceIsAllTime(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"group_by":"executor"}`)}
	q := NewProtocolCostsQuerier(f.invoke)
	if _, err := q.GetCostsSummary(context.Background(), "executor", "", time.Time{}); err != nil {
		t.Fatalf("GetCostsSummary: %v", err)
	}
	p := decodeParams(t, f.gotParams)
	// Zero since -> since_unix_nanos == 0 (all-time lower bound).
	if n, _ := p["since_unix_nanos"].(float64); n != 0 {
		t.Fatalf("since_unix_nanos = %v, want 0 for zero time", p["since_unix_nanos"])
	}
}

func TestProtocolCostsQuerier_PropagatesError(t *testing.T) {
	f := &fakeInvoke{err: errors.New("boom")}
	q := NewProtocolCostsQuerier(f.invoke)
	if _, err := q.GetCostsSummary(context.Background(), "executor", "", time.Time{}); err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestProtocolConsumerLiveness_SendsProjectRootAndDecodesResult pins the wire
// contract: the request carries project_root and the response decodes into the
// neutral result, preserving the absence signal (Found=false, nil LastSeen).
func TestProtocolConsumerLiveness_SendsProjectRootAndDecodesResult(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"project_root":"/repo/a","last_seen":"2026-10-01T12:00:00Z","found":true}`)}
	c := consumerliveness.NewProtocolClient(f.invoke, func() string { return "weft-local" })

	res, err := c.LastConsumerPulse(context.Background(), "/repo/a")
	if err != nil {
		t.Fatalf("LastConsumerPulse: %v", err)
	}
	if f.gotMethod != daemonproto.MethodWorkerLiveness {
		t.Fatalf("method = %q, want %q", f.gotMethod, daemonproto.MethodWorkerLiveness)
	}
	if got := decodeParams(t, f.gotParams)["project_root"]; got != "/repo/a" {
		t.Fatalf("project_root = %v, want /repo/a", got)
	}
	if !res.Found || res.LastSeen == nil {
		t.Fatalf("result = %+v, want Found with a LastSeen", res)
	}
}

// TestProtocolConsumerLiveness_AbsenceIsNotAnError distinguishes "the plugin
// answered: nobody is registered" from "the plugin broke". The former is a
// successful read with Found=false; the latter is an error the caller must not
// mistake for a confirmed absence.
func TestProtocolConsumerLiveness_AbsenceIsNotAnError(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"project_root":"/repo/a","found":false}`)}
	c := consumerliveness.NewProtocolClient(f.invoke, func() string { return "weft-local" })

	res, err := c.LastConsumerPulse(context.Background(), "/repo/a")
	if err != nil {
		t.Fatalf("absence must not be an error, got %v", err)
	}
	if res.Found || res.LastSeen != nil {
		t.Fatalf("result = %+v, want Found=false and no LastSeen", res)
	}
}

func TestProtocolConsumerLiveness_PropagatesError(t *testing.T) {
	f := &fakeInvoke{err: errors.New("method not found")}
	c := consumerliveness.NewProtocolClient(f.invoke, func() string { return "weft-local" })
	if _, err := c.LastConsumerPulse(context.Background(), "/repo/a"); err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestProtocolConsumerLiveness_NilClientErrors: an unwired client must REPORT
// an error rather than answer with a zero result — a caller that fails closed
// must never read the missing client as a confirmed absence.
func TestProtocolConsumerLiveness_NilClientErrors(t *testing.T) {
	var c *consumerliveness.ProtocolClient
	if _, err := c.LastConsumerPulse(context.Background(), "/repo/a"); err == nil {
		t.Fatal("nil client returned no error")
	}
	if _, err := consumerliveness.NewProtocolClient(nil, nil).LastConsumerPulse(context.Background(), "/repo/a"); err == nil {
		t.Fatal("nil invoke returned no error")
	}
}

// TestProtocolConsumerLiveness_ProviderNameResolvedAtCallTime pins why the name
// is a func and not a string: the active daemon owner can change after boot, and
// a refusal must name whichever provider is failing NOW. A nil func or an empty
// name reports "unknown" so the refusal text stays readable.
func TestProtocolConsumerLiveness_ProviderNameResolvedAtCallTime(t *testing.T) {
	owner := "weft-local"
	c := consumerliveness.NewProtocolClient(nil, func() string { return owner })
	if got := c.ProviderName(); got != "weft-local" {
		t.Fatalf("ProviderName = %q, want weft-local", got)
	}
	owner = "cloud-sdlc"
	if got := c.ProviderName(); got != "cloud-sdlc" {
		t.Fatalf("ProviderName after owner change = %q, want cloud-sdlc (resolved at call time)", got)
	}
	if got := consumerliveness.NewProtocolClient(nil, func() string { return "" }).ProviderName(); got != "unknown" {
		t.Fatalf("empty name = %q, want unknown", got)
	}
	if got := consumerliveness.NewProtocolClient(nil, nil).ProviderName(); got != "unknown" {
		t.Fatalf("nil func = %q, want unknown", got)
	}
}

// Interface conformance: the protocol clients must satisfy the same mcp
// interfaces the deleted HTTP clients did.
var (
	_ TaskEnqueuer            = (*ProtocolEnqueuer)(nil)
	_ WorkerQuerier           = (*ProtocolWorkerQuerier)(nil)
	_ TaskStatusQuerier       = (*ProtocolTaskStatusQuerier)(nil)
	_ MetricsQuerier          = (*ProtocolMetricsQuerier)(nil)
	_ GateEvalLister          = (*ProtocolMetricsQuerier)(nil)
	_ ModelValidator          = (*ProtocolModelValidator)(nil)
	_ CostsQuerier            = (*ProtocolCostsQuerier)(nil)
	_ consumerliveness.Client = (*consumerliveness.ProtocolClient)(nil)
)

func TestProtocolEnqueuerRequiresContractAndExactEcho(t *testing.T) {
	for _, raw := range []string{"null", "{}", `{"version":2,"pool_admission":true,"run_binding":true}`, `{"version":1,"pool_admission":false,"run_binding":true}`} {
		f := &fakeInvoke{result: json.RawMessage(raw)}
		if err := NewProtocolEnqueuer(f.invoke, nil).ValidateRunContract(t.Context()); err == nil {
			t.Fatalf("accepted old provider contract %s", raw)
		}
	}
	f := &fakeInvoke{result: json.RawMessage(`{"version":1,"pool_admission":true,"run_binding":true}`)}
	if err := NewProtocolEnqueuer(f.invoke, nil).ValidateRunContract(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.gotMethod != "run_contract" {
		t.Fatalf("negotiation method=%s", f.gotMethod)
	}
	f.result = json.RawMessage(`{"status":"enqueued"}`)
	req := EnqueueRequest{AdmissionKey: "key", Run: executor.RunAdmission{RunID: "run", DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Placement: "pool"}, TaskID: "task", RequiredEngine: "engine", Contract: coreproto.EnqueueContract{ExecutionTimeout: "30m"}}
	if err := NewProtocolEnqueuer(f.invoke, nil).SubmitTask(t.Context(), req); err == nil {
		t.Fatal("old acceptance without identity echo succeeded")
	}
}
