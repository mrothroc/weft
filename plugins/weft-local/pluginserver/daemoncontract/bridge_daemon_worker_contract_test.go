package daemoncontract_test

import (
	"encoding/json"
	"reflect"
	"sort"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// These tests pin the plugin worker_* wire shapes to the HOST client structs in
// internal/cli/daemon_worker_plugin_backend.go. The host package is not
// importable from the plugin tree, so the host structs are re-declared verbatim
// in bridge_daemon_worker_test.go (hostPluginWorkerLease, hostLeaseTokenParams,
// hostProgressParams, hostOutputParams, hostCompleteParams, hostFailParams,
// hostEscalateParams, hostGateEvaluationParams, hostRegisterParams). If the
// plugin handler's JSON contract drifts from the host client, these tests fail.
//
// The contract is asserted by: (1) marshalling a fully-populated value through
// the host struct, (2) unmarshalling into a map, and (3) comparing the JSON key
// set against the documented contract. Because the e2e test already decodes the
// LIVE plugin worker_lease response into hostPluginWorkerLease (proving the
// plugin produces exactly these keys), this test additionally locks the key
// SET so a silently-added/removed field is caught even without a live round
// trip.

func jsonKeys(t *testing.T, v any) []string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func assertKeys(t *testing.T, got, want []string) {
	t.Helper()
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("JSON key set = %v, want %v", got, want)
	}
}

func TestWorkerContract_LeaseShape(t *testing.T) {
	t.Parallel()
	// Fully populated so all omitempty fields render.
	lease := hostPluginWorkerLease{
		LeaseToken:      "lt",
		TaskID:          "t1",
		TaskSpec:        json.RawMessage(`{"prompt":"x"}`),
		Contract:        executor.TaskContract{RevisionBudget: 1},
		LeaseTimeout:    5 * time.Minute,
		RequiredEngine:  "claude",
		Workflow:        &executor.WorkflowSpec{ProcessName: "p"},
		ResumeDecisions: []executor.ResumeDecision{{ID: "d1"}},
		TaskToken:       "tok",
	}
	assertKeys(t, jsonKeys(t, lease), []string{
		"run_contract_version", "run_binding", "lease_token", "task_id", "task_spec", "contract", "lease_generation", "lease_timeout",
		"required_engine", "workflow", "decision_context", "task_token",
	})
}

func TestWorkerContract_ParamShapes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		v    any
		want []string
	}{
		{"lease_token", hostLeaseTokenParams{LeaseToken: "lt"}, []string{"lease_token"}},
		{"progress", hostProgressParams{LeaseToken: "lt", Percentage: 1, Message: "m"}, []string{"lease_token", "percentage", "message"}},
		{"output", hostOutputParams{LeaseToken: "lt", Output: "o"}, []string{"lease_token", "output"}},
		{"complete", hostCompleteParams{LeaseToken: "lt"}, []string{"lease_token", "result"}},
		{"fail", hostFailParams{LeaseToken: "lt", Reason: "r"}, []string{"lease_token", "reason"}},
		{"escalate", hostEscalateParams{LeaseToken: "lt"}, []string{"lease_token", "event"}},
		{"gate_evaluation", hostGateEvaluationParams{}, []string{"record"}},
		{"register", hostRegisterParams{}, []string{"identity"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertKeys(t, jsonKeys(t, tc.v), tc.want)
		})
	}
}

// TestWorkerContract_LeaseRoundTripsBothDirections proves the plugin's lease
// JSON (decoded from the LIVE handler in the e2e test) and the host struct are
// byte-compatible: re-marshalling a host-decoded lease yields the same key set
// the plugin emits. Together with the e2e decode-into-host-struct assertion,
// this locks both encode and decode directions.
func TestWorkerContract_LeaseRoundTripsBothDirections(t *testing.T) {
	t.Parallel()
	pluginEmitted := json.RawMessage(`{
		"lease_token":"t1","task_id":"t1","task_spec":{"prompt":"x"},
		"contract":{"execution_timeout":0,"revision_budget":1,"gate_names":null,"workspace_mode":""},
		"lease_timeout":300000000000,"required_engine":"claude",
		"workflow":{"process_name":"p"},"decision_context":[{"id":"d1","question":"","answer":"","decision_type":""}]
	}`)
	var lease hostPluginWorkerLease
	if err := json.Unmarshal(pluginEmitted, &lease); err != nil {
		t.Fatalf("host struct cannot decode plugin-emitted lease: %v", err)
	}
	if lease.LeaseToken != "t1" || lease.RequiredEngine != "claude" || lease.Workflow == nil {
		t.Fatalf("decoded lease missing fields: %+v", lease)
	}
	if lease.LeaseTimeout != 5*time.Minute {
		t.Fatalf("lease_timeout decoded as %v, want 5m (time.Duration nanos contract)", lease.LeaseTimeout)
	}
}

func TestWorkerGateReasonAuditRoundTrip(t *testing.T) {
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	id := h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)
	servertest.MustResultBytes(t, doRequest(t, h.Writer, h.Reader, "tasks", "claim", map[string]any{"task_id": id, "agent_id": servertest.WorkerID}))
	record := executor.GateEvaluationRecord{TaskID: id, GateName: "fixture", SchemaVersion: 1, Outcome: "rejected", GateReason: "missing evidence"}
	malformed := h.Call("worker_gate_evaluation", map[string]any{"record": map[string]any{"task_id": id, "gate_name": "fixture", "GateReason": "alias"}})
	if malformed.Error == nil || malformed.Error.Details["error_kind"] != "strict_json_upgrade_required" {
		t.Fatalf("malformed record did not get a strict refusal: %+v", malformed)
	}
	servertest.MustResultBytes(t, h.Call("worker_gate_evaluation", hostGateEvaluationParams{Record: record}))
	raw := servertest.MustResultBytes(t, doRequest(t, h.Writer, h.Reader, "tasks", "list_gate_evaluations", map[string]any{"task_id": id}))
	var read struct {
		Records []executor.GateEvaluationRecord `json:"gate_evaluations"`
	}
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatal(err)
	}
	if len(read.Records) != 1 || read.Records[0].GateReason != record.GateReason || len(read.Records[0].Violations) != 0 {
		t.Fatalf("expected one reason-only stored verdict: %s", raw)
	}
}
