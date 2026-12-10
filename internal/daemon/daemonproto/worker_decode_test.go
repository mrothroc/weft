package daemonproto

import (
	"wefthq.dev/weft/core/plugin/daemonproto"

	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestDecodeWorkerLease(t *testing.T) {
	for _, in := range []struct {
		name, raw, missing string
		bad                bool
	}{
		{"token_only", `{"lease_token":"token"}`, "task_id", true},
		{"id_only", `{"task_id":"item"}`, "lease_token", true},
		{"null_token", `{"task_id":"item","lease_token":null}`, "lease_token", true},
		{"null_id", `{"task_id":null,"lease_token":"token"}`, "task_id", true},
		{"syntax", "{", "", true}, {"wrong_type", `{"lease_token":42}`, "", true},
		{"absent", "", "", false}, {"null", "null", "", false}, {"object", "{}", "", false},
		{"both_empty", `{"lease_token":"","task_id":""}`, "", false},
		{"legacy_full", `{"lease_token":"token","task_id":"item"}`, "run_contract_version", true},
	} {
		t.Run(in.name, func(t *testing.T) {
			lease, err := daemonproto.DecodeWorkerLease(json.RawMessage(in.raw))
			if in.bad {
				var pe *transport.ProtocolError
				if !errors.As(err, &pe) || pe.ErrorCode() != CodeInternal || pe.ErrorKind() != ErrorKindMalformedLease || pe.Details[daemonproto.ErrorKindDetailKey] != "malformed_lease" {
					t.Fatalf("error=%v typed=%+v", err, pe)
				}
				if !strings.Contains(pe.Message, "worker_lease") || in.missing != "" && !strings.Contains(pe.Message, in.missing) {
					t.Fatalf("diagnostic=%q", pe.Message)
				}
				if lease.RunContractVersion != 0 || !sameTaskLeaseForWireTest(lease.ToTaskLease(), executor.TaskLease{}) {
					t.Fatalf("malformed lease returned data: %+v", lease)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if in.name == "legacy_full" {
				if lease.LeaseToken != "token" || lease.TaskID != "item" || lease.ExecutionID != "" || lease.LeaseGeneration != "" || lease.LeaseTimeout != 0 {
					t.Fatalf("legacy lease=%+v", lease)
				}
			} else if lease.RunContractVersion != 0 || !sameTaskLeaseForWireTest(lease.ToTaskLease(), executor.TaskLease{}) {
				t.Fatalf("no-work=%+v", lease)
			}
		})
	}
}

func TestDecodeDaemonResponse(t *testing.T) {
	t.Run("nil", func(t *testing.T) {
		raw, err := DecodeDaemonResponse("worker_lease", nil)
		var pe *transport.ProtocolError
		if raw != nil || !errors.As(err, &pe) || pe.ErrorCode() != CodeInternal || pe.ErrorKind() != ErrorKindNilDaemonResponse || pe.Details[daemonproto.ErrorKindDetailKey] != "nil_daemon_response" || !strings.Contains(pe.Message, "worker_lease") {
			t.Fatalf("result=%s error=%v", raw, err)
		}
	})
	t.Run("provider_error_identity", func(t *testing.T) {
		pe := daemonproto.ErrorWithKind(daemonproto.CodeInvalidParams, "bad input", "field")
		raw, err := DecodeDaemonResponse("worker_ack", &transport.Response{Error: pe, Result: json.RawMessage(`{"ignored":true}`)})
		if raw != nil || err != pe {
			t.Fatalf("result=%s error=%v", raw, err)
		}
	})
	for _, in := range []struct{ name, raw string }{{"empty", ""}, {"null", "null"}, {"opaque", " { \"opaque\": true } "}} {
		t.Run(in.name, func(t *testing.T) {
			response := &transport.Response{Result: json.RawMessage(in.raw)}
			raw, err := DecodeDaemonResponse("method", response)
			if err != nil || string(raw) != in.raw {
				t.Fatalf("result=%s error=%v", raw, err)
			}
			if len(raw) > 0 && &raw[0] != &response.Result[0] {
				t.Fatal("result bytes copied")
			}
		})
	}
}

func TestDecodeWorkerRegisterParams(t *testing.T) {
	for _, in := range []struct{ name, raw string }{{"absent", ""}, {"null", "null"}, {"empty_object", "{}"}, {"null_identity", `{"identity":null}`}, {"missing_id", `{"identity":{}}`}, {"null_id", `{"identity":{"worker_id":null}}`}, {"empty_id", `{"identity":{"worker_id":""}}`}, {"spaces", `{"identity":{"worker_id":" \t\n"}}`}, {"type", `{"identity":{"worker_id":1}}`}} {
		t.Run(in.name, func(t *testing.T) {
			p, err := DecodeWorkerRegisterParams(json.RawMessage(in.raw))
			var pe *transport.ProtocolError
			if !errors.As(err, &pe) || pe.Code != daemonproto.CodeInvalidParams {
				t.Fatalf("params=%+v error=%v", p, err)
			}
			if in.name != "type" && !strings.Contains(pe.Message, "identity.worker_id") {
				t.Fatalf("diagnostic=%s", pe.Message)
			}
		})
	}
	t.Run("valid_identity_preserved", func(t *testing.T) {
		p, err := DecodeWorkerRegisterParams(json.RawMessage(`{"identity":{"worker_id":" worker "}}`))
		if err != nil || p.Identity.WorkerID != " worker " || p.Identity.MaxParallel != 0 || p.Identity.Engines != nil {
			t.Fatalf("params=%+v error=%v", p, err)
		}
	})
}

func TestDecodeWorkerRequiredIdentifiers(t *testing.T) {
	operations := []struct {
		name, field, valid string
		decode             func(json.RawMessage) error
	}{
		{"ack", "lease_token", `{"lease_token":"token"}`, func(raw json.RawMessage) error { _, err := DecodeWorkerAckParams(raw); return err }},
		{"progress", "lease_token", `{"lease_token":"token"}`, func(raw json.RawMessage) error { _, err := DecodeWorkerProgressParams(raw); return err }},
		{"output", "lease_token", `{"lease_token":"token"}`, func(raw json.RawMessage) error { _, err := DecodeWorkerOutputParams(raw); return err }},
		{"complete", "lease_token", `{"lease_token":"token"}`, func(raw json.RawMessage) error { _, err := daemonproto.DecodeWorkerCompleteParams(raw); return err }},
		{"fail", "lease_token", `{"lease_token":"token"}`, func(raw json.RawMessage) error { _, err := daemonproto.DecodeWorkerFailParams(raw); return err }},
		{"escalate", "lease_token", `{"lease_token":"token"}`, func(raw json.RawMessage) error { _, err := daemonproto.DecodeWorkerEscalateParams(raw); return err }},
		{"gate_evaluation", "record.task_id", `{"record":{"task_id":"item","gate_name":"gate"}}`, func(raw json.RawMessage) error { _, err := DecodeWorkerGateEvaluationParams(raw); return err }},
		{"workflow_state", "lease_token", `{"lease_token":"token"}`, func(raw json.RawMessage) error { _, err := DecodeWorkerWorkflowStateParams(raw); return err }},
		{"renew", "lease.lease_token", `{"lease":{"lease_token":"token"}}`, func(raw json.RawMessage) error { _, err := daemonproto.DecodeWorkerRenewParams(raw); return err }},
		{"decline", "lease.lease_token", `{"lease":{"lease_token":"token"}}`, func(raw json.RawMessage) error { _, err := daemonproto.DecodeWorkerDeclineParams(raw); return err }},
		{"hold_workspace_recovery", "lease.lease_token", `{"execution_id":"execution","lease":{"lease_token":"token","lease_generation":"1"},"reason":"tmpdir_uncovered_changes","runtime_locator":"/tmp/allocation"}`, func(raw json.RawMessage) error {
			_, err := daemonproto.DecodeWorkerHoldWorkspaceRecoveryParams(raw)
			return err
		}},
	}
	for _, op := range operations {
		t.Run(op.name, func(t *testing.T) {
			inputs := []struct{ name, raw string }{{"absent", ""}, {"null", "null"}, {"missing", "{}"}, {"empty", `{"lease_token":""}`}, {"null_field", `{"lease_token":null}`}}
			switch op.field {
			case "record.task_id":
				inputs[3].raw = `{"record":{"task_id":""}}`
				inputs[4].raw = `{"record":{"task_id":null}}`
			case "lease.lease_token":
				inputs[3].raw = `{"lease":{"lease_token":""}}`
				inputs[4].raw = `{"lease":{"lease_token":null}}`
			}
			for _, in := range inputs {
				t.Run(in.name, func(t *testing.T) {
					err := op.decode(json.RawMessage(in.raw))
					var pe *transport.ProtocolError
					if !errors.As(err, &pe) || pe.Code != daemonproto.CodeInvalidParams || !strings.Contains(pe.Message, op.field) {
						t.Fatalf("error=%v, want INVALID_PARAMS naming %s", err, op.field)
					}
				})
			}
			t.Run("valid_optional_defaults", func(t *testing.T) {
				if err := op.decode(json.RawMessage(op.valid)); err != nil {
					t.Fatal(err)
				}
			})
			t.Run("syntax", func(t *testing.T) {
				err := op.decode(json.RawMessage("{"))
				var pe *transport.ProtocolError
				if !errors.As(err, &pe) || pe.Code != daemonproto.CodeInvalidParams || !strings.HasPrefix(pe.Message, "parse worker params:") {
					t.Fatalf("error=%v", err)
				}
			})
		})
	}
}

func sameTaskLeaseForWireTest(a, b executor.TaskLease) bool {
	return a.Run.Equal(b.Run) && a.LeaseGeneration == b.LeaseGeneration && a.LeaseToken == b.LeaseToken && a.ExecutionID == b.ExecutionID && a.TaskID == b.TaskID && a.LeaseTimeout == b.LeaseTimeout && a.RequiredEngine == b.RequiredEngine && a.TaskToken == b.TaskToken && reflect.DeepEqual(a.TaskSpec, b.TaskSpec) && reflect.DeepEqual(a.Contract, b.Contract) && reflect.DeepEqual(a.Workflow, b.Workflow) && reflect.DeepEqual(a.ResumeDecisions, b.ResumeDecisions)
}

func TestWorkerGateReasonStrictCompatibility(t *testing.T) {
	for _, tc := range []struct{ member, want string }{
		{"", ""},
		{`,"gate_reason":""`, ""},
		{`,"gate_reason":"missing evidence"`, "missing evidence"},
	} {
		got, err := DecodeWorkerGateEvaluationParams([]byte(`{"record":{"task_id":"task"` + tc.member + `}}`))
		if err != nil || got.Record.GateReason != tc.want {
			t.Fatalf("member %q: %+v, %v", tc.member, got, err)
		}
	}
	for _, member := range []string{`"GateReason":"alias"`, `"gate_reason":2`, `"gate_reason":"one","gate_reason":"two"`, `"unknown":"value"`} {
		_, err := DecodeWorkerGateEvaluationParams([]byte(`{"record":{"task_id":"task",` + member + `}}`))
		if pe := asProtocolError(t, err); pe.Details["error_kind"] != "strict_json_upgrade_required" {
			t.Fatalf("member %q: %v", member, err)
		}
	}
	var old struct {
		Record struct {
			TaskID string `json:"task_id"`
		} `json:"record"`
	}
	err := daemonproto.DecodeParams([]byte(`{"record":{"task_id":"task","gate_reason":"missing evidence"}}`), &old, "worker")
	if pe := asProtocolError(t, err); pe.Details["error_kind"] != "strict_json_upgrade_required" || pe.Details["rule"] != "unknown_field" {
		t.Fatalf("old strict decoder returned %v", err)
	}
}
