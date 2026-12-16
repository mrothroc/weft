package daemonproto

import (
	"wefthq.dev/weft/core/plugin/daemonproto"

	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
)

// These adapters select the operation boundary; generic codec behavior stays pinned.
// The generic codec remains independently characterized when the boundary tightens.
func characterizationWorkerParams(raw json.RawMessage, out any, method string) error {
	switch method {
	case "register":
		p, err := DecodeWorkerRegisterParams(raw)
		*out.(*WorkerRegisterParams) = p
		return err
	case "ack":
		p, err := DecodeWorkerAckParams(raw)
		*out.(*LeaseTokenParams) = p
		return err
	case "progress":
		p, err := DecodeWorkerProgressParams(raw)
		*out.(*WorkerProgressParams) = p
		return err
	case "output":
		p, err := DecodeWorkerOutputParams(raw)
		*out.(*WorkerOutputParams) = p
		return err
	case "complete":
		p, err := daemonproto.DecodeWorkerCompleteParams(raw)
		*out.(*daemonproto.WorkerCompleteParams) = p
		return err
	case "fail":
		p, err := daemonproto.DecodeWorkerFailParams(raw)
		*out.(*daemonproto.WorkerFailParams) = p
		return err
	case "escalate":
		p, err := daemonproto.DecodeWorkerEscalateParams(raw)
		*out.(*daemonproto.WorkerEscalateParams) = p
		return err
	case "gate_evaluation":
		p, err := DecodeWorkerGateEvaluationParams(raw)
		*out.(*WorkerGateEvaluationParams) = p
		return err
	case "workflow_state":
		p, err := DecodeWorkerWorkflowStateParams(raw)
		*out.(*BoundWorkerWorkflowStateParams) = p
		return err
	case "renew":
		p, err := daemonproto.DecodeWorkerRenewParams(raw)
		*out.(*daemonproto.WorkerExecutionBinding) = p
		return err
	case "decline":
		p, err := daemonproto.DecodeWorkerDeclineParams(raw)
		*out.(*daemonproto.WorkerExecutionBinding) = p
		return err
	case "hold_workspace_recovery":
		p, err := daemonproto.DecodeWorkerHoldWorkspaceRecoveryParams(raw)
		*out.(*daemonproto.WorkerHoldWorkspaceRecoveryParams) = p
		return err
	default:
		return DecodeParams(raw, out, method)
	}
}

func TestDaemonprotoCharacterization_WorkerRequests(t *testing.T) {
	const leaseLossFrame = `{"loss":{"execution_id":"execution","task_id":"item","lease":{"lease_token":"token","lease_generation":"generation"},"reason":"expired","observed_at":"2026-01-02T03:04:05Z"}}`
	operations := []struct {
		name  string
		fresh func() any
		valid string
		keys  []string
	}{
		{"register", func() any { return &WorkerRegisterParams{} }, `{"identity":{"worker_id":"worker","engines":["engine"],"max_parallel":1,"version":"v"},"scope_id":"scope"}`, []string{"identity"}},
		{"ack", func() any { return &LeaseTokenParams{} }, `{"lease_token":"token"}`, []string{"lease_token"}},
		{"progress", func() any { return &WorkerProgressParams{} }, `{"lease_token":"token","percentage":25,"message":"running"}`, []string{"lease_token", "message", "percentage"}},
		{"output", func() any { return &WorkerOutputParams{} }, `{"lease_token":"token","output":"line"}`, []string{"lease_token", "output"}},
		{"complete", func() any { return &daemonproto.WorkerCompleteParams{} }, `{"lease_token":"token","result":{"success":true}}`, []string{"lease_token", "result"}},
		{"fail", func() any { return &daemonproto.WorkerFailParams{} }, `{"lease_token":"token","reason":"failed"}`, []string{"lease_token", "reason"}},
		{"escalate", func() any { return &daemonproto.WorkerEscalateParams{} }, `{"lease_token":"token","event":{"question":"help","options":["Continue","continue","Continue","Stop: preserve files"]}}`, []string{"event", "lease_token"}},
		{"gate_evaluation", func() any { return &WorkerGateEvaluationParams{} }, `{"record":{"task_id":"item","gate_name":"gate"}}`, []string{"record"}},
		{"workflow_state", func() any { return &BoundWorkerWorkflowStateParams{} }, `{"lease_token":"token","from":"","state":"running"}`, []string{"from", "lease_token", "state"}},
		{"renew", func() any { return &daemonproto.WorkerExecutionBinding{} }, `{"execution_id":"execution","lease":{"lease_token":"token","lease_generation":"generation"}}`, []string{}},
		{"decline", func() any { return &daemonproto.WorkerExecutionBinding{} }, `{"execution_id":"execution","lease":{"lease_token":"token","lease_generation":"generation"}}`, []string{}},
		{"hold_workspace_recovery", func() any { return &daemonproto.WorkerHoldWorkspaceRecoveryParams{} }, `{"execution_id":"execution","lease":{"lease_token":"token","lease_generation":"generation"},"reason":"tmpdir_uncovered_changes","runtime_locator":"/tmp/allocation"}`, []string{"reason", "runtime_locator"}},
		{"lease_lost", func() any { return &daemonproto.WorkerLeaseLostParams{} }, leaseLossFrame, []string{"loss"}},
		{"liveness", func() any { return &WorkerLivenessParams{} }, `{"project_root":"/temporary/project"}`, []string{"project_root"}},
		{"mint_credential", func() any { return &WorkerMintCredentialParams{} }, `{"worker_id":"worker","scope_id":"scope"}`, []string{"worker_id"}},
		{"revoke_credential", func() any { return &WorkerRevokeCredentialParams{} }, `{"worker_id":"worker"}`, []string{"worker_id"}},
		{"refresh_stored", func() any { return &WorkerRefreshStoredParams{} }, `{"worker_id":"worker","refresh_token":"refresh","scope_id":"scope"}`, []string{"refresh_token", "worker_id"}},
		{"derive_root_credential", func() any { return &WorkerDeriveRootCredentialParams{} }, `{"project_root":"/temporary/project"}`, []string{"project_root"}},
	}
	for _, op := range operations {
		t.Run(op.name, func(t *testing.T) {
			for _, in := range []struct {
				name, raw string
				invalid   bool
			}{
				{"absent", "", false}, {"null", "null", false}, {"empty_object", "{}", false},
				{"unknown_refused", `{"unknown":"ignored"}`, true},
				{"union_refused", `{"identity":null,"lease_token":null,"record":null,"worker_id":null,"project_root":null,"refresh_token":null}`, true},
				{"syntax", "{", true}, {"array", "[]", true}, {"scalar", "42", true},
			} {
				t.Run(in.name, func(t *testing.T) {
					generic := op.fresh()
					genericErr := DecodeParams(json.RawMessage(in.raw), generic, op.name)
					if (genericErr != nil) != in.invalid {
						t.Fatalf("generic codec error = %v", genericErr)
					}
					tightened := op.name == "register" || op.name == "ack" || op.name == "progress" || op.name == "output" || op.name == "complete" || op.name == "fail" || op.name == "escalate" || op.name == "gate_evaluation" || op.name == "workflow_state" || op.name == "renew" || op.name == "decline" || op.name == "hold_workspace_recovery"
					out := op.fresh()
					err := characterizationWorkerParams(json.RawMessage(in.raw), out, op.name)
					if in.invalid || tightened {
						var pe *transport.ProtocolError
						if !errors.As(err, &pe) || pe.Code != daemonproto.CodeInvalidParams {
							t.Fatalf("error = %v, want INVALID_PARAMS", err)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(out, op.fresh()) {
						t.Fatalf("decoded = %#v, want zero optional/required fields", out)
					}
				})
			}
			t.Run("representative_and_keys", func(t *testing.T) {
				out := op.fresh()
				if err := characterizationWorkerParams(json.RawMessage(op.valid), out, op.name); err != nil {
					t.Fatal(err)
				}
				if reflect.DeepEqual(out, op.fresh()) {
					t.Fatalf("representative decoded to zero: %s", op.valid)
				}
				switch p := out.(type) {
				case *WorkerRegisterParams:
					if p.Identity.WorkerID != "worker" || !reflect.DeepEqual(p.Identity.Engines, []string{"engine"}) || p.Identity.MaxParallel != 1 || p.Identity.Version != "v" || p.ScopeID != "scope" {
						t.Fatalf("identity = %+v scope_id = %q", p.Identity, p.ScopeID)
					}
				case *LeaseTokenParams:
					if p.LeaseToken != "token" {
						t.Fatalf("ack = %+v", p)
					}
				case *WorkerProgressParams:
					if p.LeaseToken != "token" || p.Percentage != 25 || p.Message != "running" {
						t.Fatalf("progress = %+v", p)
					}
				case *WorkerOutputParams:
					if p.LeaseToken != "token" || p.Output != "line" {
						t.Fatalf("output = %+v", p)
					}
				case *daemonproto.WorkerCompleteParams:
					if p.LeaseToken != "token" || !p.Result.Success {
						t.Fatalf("complete = %+v", p)
					}
				case *daemonproto.WorkerFailParams:
					if p.LeaseToken != "token" || p.Reason != "failed" {
						t.Fatalf("fail = %+v", p)
					}
				case *daemonproto.WorkerEscalateParams:
					if p.LeaseToken != "token" || p.Event.Question != "help" {
						t.Fatalf("escalate = %+v", p)
					}
					if want := []string{"Continue", "continue", "Continue", "Stop: preserve files"}; !reflect.DeepEqual(p.Event.Options, want) {
						t.Fatalf("decoded escalation options lost or changed: got %q, want %q", p.Event.Options, want)
					}
				case *WorkerGateEvaluationParams:
					if p.Record.TaskID != "item" || p.Record.GateName != "gate" {
						t.Fatalf("record = %+v", p.Record)
					}
				case *BoundWorkerWorkflowStateParams:
					if p.LeaseToken != "token" || p.From != "" || p.State != "running" {
						t.Fatalf("workflow = %+v", p)
					}
				case *daemonproto.WorkerExecutionBinding:
					if p.ExecutionID != "execution" || p.Lease == nil || p.Lease.Token != "token" || p.Lease.Generation != "generation" {
						t.Fatalf("binding = %+v", p)
					}
				case *daemonproto.WorkerHoldWorkspaceRecoveryParams:
					if p.ExecutionID != "execution" || p.Lease == nil || p.Lease.Token != "token" || p.Lease.Generation != "generation" ||
						p.Reason != "tmpdir_uncovered_changes" || p.RuntimeLocator != "/tmp/allocation" {
						t.Fatalf("workspace recovery hold = %+v", p)
					}
				case *daemonproto.WorkerLeaseLostParams:
					if p.Loss.ExecutionID != "execution" || p.Loss.TaskID != "item" || p.Loss.Lease.Token != "token" || p.Loss.Lease.Generation != "generation" || p.Loss.Reason != executor.LeaseLossExpired {
						t.Fatalf("loss = %+v", p.Loss)
					}
				case *WorkerLivenessParams:
					if p.ProjectRoot != "/temporary/project" {
						t.Fatalf("liveness = %+v", p)
					}
				case *WorkerMintCredentialParams:
					if p.WorkerID != "worker" || p.ScopeID != "scope" {
						t.Fatalf("mint = %+v", p)
					}
				case *WorkerRevokeCredentialParams:
					if p.WorkerID != "worker" {
						t.Fatalf("revoke = %+v", p)
					}
				case *WorkerRefreshStoredParams:
					if p.WorkerID != "worker" || p.RefreshToken != "refresh" || p.ScopeID != "scope" {
						t.Fatalf("refresh = %+v", p)
					}
				case *WorkerDeriveRootCredentialParams:
					if p.ProjectRoot != "/temporary/project" {
						t.Fatalf("derive = %+v", p)
					}
				}

				encoded, err := json.Marshal(out)
				if err != nil {
					t.Fatal(err)
				}
				again := op.fresh()
				if err := characterizationWorkerParams(encoded, again, op.name); err != nil {
					t.Fatal(err)
				}
				if p, ok := out.(*daemonproto.WorkerEscalateParams); ok {
					q := again.(*daemonproto.WorkerEscalateParams)
					if p.Event.TaskSpec != nil || string(q.Event.TaskSpec) != "null" {
						t.Fatalf("task_spec absent/null round trip = %s/%s", p.Event.TaskSpec, q.Event.TaskSpec)
					}
					q.Event.TaskSpec = nil
				}
				if !reflect.DeepEqual(out, again) {
					t.Fatalf("round trip: %#v != %#v", out, again)
				}
				zero, err := json.Marshal(op.fresh())
				if err != nil {
					t.Fatal(err)
				}
				var object map[string]json.RawMessage
				if err := json.Unmarshal(zero, &object); err != nil {
					t.Fatal(err)
				}
				keys := make([]string, 0, len(object))
				for key := range object {
					keys = append(keys, key)
				}
				sort.Strings(keys)
				if !reflect.DeepEqual(keys, op.keys) {
					t.Fatalf("zero keys = %v, want %v", keys, op.keys)
				}
			})
		})
	}
	t.Run("partial_execution_binding", func(t *testing.T) {
		for _, raw := range []string{`{"execution_id":"execution"}`, `{"lease":{"lease_token":"token"}}`, `{"lease":{"lease_generation":"generation"}}`} {
			var out LeaseTokenParams
			err := characterizationWorkerParams(json.RawMessage(raw), &out, "ack")
			var pe *transport.ProtocolError
			if !errors.As(err, &pe) || pe.Code != daemonproto.CodeInvalidParams {
				t.Fatalf("partial binding error = %v", err)
			}
			var generic LeaseTokenParams
			if err := DecodeParams(json.RawMessage(raw), &generic, "ack"); err != nil {
				t.Fatal(err)
			}
			if out.LeaseToken != "" {
				t.Fatalf("top-level token = %q", out.LeaseToken)
			}
		}
	})
	t.Run("string_type_mismatch", func(t *testing.T) {
		var out LeaseTokenParams
		var pe *transport.ProtocolError
		err := characterizationWorkerParams(json.RawMessage(`{"lease_token":17}`), &out, "ack")
		if !errors.As(err, &pe) || pe.Code != daemonproto.CodeInvalidParams {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("legacy_gate_alias_refused", func(t *testing.T) {
		for _, in := range []struct{ raw, id, gate string }{
			{`{"record":{"TaskID":"legacy","GateName":"old"}}`, "legacy", "old"},
			{`{"record":{"task_id":"current","TaskID":"legacy","gate_name":"new","GateName":"old"}}`, "current", "new"},
			{`{"record":{"task_id":"","TaskID":"legacy","gate_name":"","GateName":"old"}}`, "legacy", "old"},
		} {
			var out WorkerGateEvaluationParams
			err := DecodeParams(json.RawMessage(in.raw), &out, "gate")
			var pe *transport.ProtocolError
			if !errors.As(err, &pe) || pe.Details["error_kind"] != "strict_json_upgrade_required" {
				t.Fatalf("legacy payload must upgrade: %v", err)
			}

		}
	})
	t.Run("loss_timestamp", func(t *testing.T) {
		var out daemonproto.WorkerLeaseLostParams
		if err := DecodeParams(json.RawMessage(leaseLossFrame), &out, "loss"); err != nil {
			t.Fatal(err)
		}
		if out.Loss.ObservedAt.Format(time.RFC3339) != "2026-01-02T03:04:05Z" {
			t.Fatalf("observed_at = %v", out.Loss.ObservedAt)
		}
	})
	// The codec accepts these empty shapes; actual no-argument handlers are exercised in pluginserver.
	for _, method := range []string{"heartbeat", "lease", "deregister", "list", "refresh"} {
		t.Run("no_arguments_"+method, func(t *testing.T) {
			for _, raw := range []string{"", "null", "{}"} {
				var out WorkerRefreshParams
				if err := DecodeParams(json.RawMessage(raw), &out, method); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func characterizationLease(raw json.RawMessage) (daemonproto.WorkerLeaseResult, error) {
	return daemonproto.DecodeWorkerLease(raw)
}

func TestDaemonprotoCharacterization_WorkerLeaseResponses(t *testing.T) {
	for _, in := range []struct {
		name, raw, token, id string
		invalid              bool
	}{
		{"absent", "", "", "", false}, {"null", "null", "", "", false}, {"empty_object", "{}", "", "", false},
		{"both_empty", `{"lease_token":"","task_id":""}`, "", "", false},
		{"token_only", `{"lease_token":"token"}`, "token", "", true},
		{"id_only", `{"task_id":"item"}`, "", "item", true},
		{"null_token", `{"lease_token":null,"task_id":"item"}`, "", "item", true},
		{"legacy", `{"lease_token":"token","task_id":"item","unknown":true}`, "token", "item", true},
		{"syntax", "{", "", "", true}, {"token_type", `{"lease_token":1}`, "", "", true}, {"id_type", `{"task_id":[]}`, "", "", true},
	} {
		t.Run(in.name, func(t *testing.T) {
			out, err := characterizationLease(json.RawMessage(in.raw))
			if (err != nil) != in.invalid {
				t.Fatalf("error = %v", err)
			}
			if in.invalid {
				return
			}
			lease := out.ToTaskLease()
			if lease.LeaseToken != in.token || lease.TaskID != in.id {
				t.Fatalf("identity = %q/%q", lease.LeaseToken, lease.TaskID)
			}
			if lease.ExecutionID != "" || lease.LeaseGeneration != "" || lease.LeaseTimeout != 0 {
				t.Fatalf("absent optional authority = %+v", lease)
			}
		})
	}
	t.Run("optional_fields_and_conversion", func(t *testing.T) {
		raw := json.RawMessage(`{"run_contract_version":1,"run_binding":{"run_id":"run","attempt":1,"dispatched_at":"2026-10-01T00:00:00Z","placement":"pool","lease":{"lease_token":"token","lease_generation":"generation"}},"lease_token":"token","task_id":"item","execution_id":"execution","lease_generation":"generation","lease_timeout":30000000000,"task_token":"credential","required_engine":"engine","task_spec":{"prompt":"run"},"workflow":{"process_name":"process","start_state":"ready","target_state":"done"},"decision_context":[{}]}`)
		out, err := characterizationLease(raw)
		if err != nil {
			t.Fatal(err)
		}
		lease := out.ToTaskLease()
		if lease.ExecutionID != "execution" || lease.LeaseGeneration != "generation" || lease.LeaseTimeout != 30*time.Second || lease.TaskToken != "credential" || lease.RequiredEngine != "engine" || string(lease.TaskSpec) != `{"prompt":"run"}` || lease.Workflow == nil || len(lease.ResumeDecisions) != 1 {
			t.Fatalf("lease = %+v", lease)
		}
		if lease.Workflow.ProcessName != "process" || lease.Workflow.StartState != "ready" || lease.Workflow.TargetState != "done" {
			t.Fatalf("workflow = %+v", lease.Workflow)
		}
		reverse := daemonproto.WorkerLeaseResultFromTaskLease(&lease)
		if reverse.TaskToken != "" {
			t.Fatalf("local reverse copied credential: %q", reverse.TaskToken)
		}
		lease.TaskToken = ""
		if !sameTaskLeaseForWireTest(reverse.ToTaskLease(), lease) {
			t.Fatalf("reverse conversion = %+v", reverse)
		}
	})
}

func TestDaemonprotoCharacterization_WorkerResponseShapes(t *testing.T) {
	for _, op := range []struct {
		name  string
		fresh func() any
		raw   string
	}{
		{"register", func() any { return &worker.RegisterResponse{} }, `{"worker_id":"worker","accepted":true,"heartbeat_interval":30000000000}`},
		{"heartbeat", func() any { return &worker.HeartbeatResponse{} }, `{"ok":true,"server_time":"2026-01-02T03:04:05Z"}`},
		{"renew", func() any { return &worker.LeaseRenewal{} }, `{"lease":{"lease_token":"token","lease_generation":"generation"},"server_time":"2026-01-02T03:04:05Z","expires_at":"2026-01-02T03:05:05Z"}`},
		{"workflow_echo", func() any { return &daemonproto.WorkflowStateResult{} }, `{"state":"running"}`},
		{"mint_credential", func() any { return &WorkerMintCredentialResult{} }, `{"credential":{"worker_id":"worker","access_token":"access","scope_id":"scope"}}`},
		{"refresh", func() any { return &WorkerRefreshResult{} }, `{"credential":{"worker_id":"worker","refresh_token":"refresh"}}`},
		{"refresh_stored", func() any { return &WorkerRefreshStoredResult{} }, `{"credential":{"worker_id":"worker","refresh_token":"refresh"}}`},
		{"derive_root_credential", func() any { return &WorkerDeriveRootCredentialResult{} }, `{"worker_id":"worker","root_fingerprint":"fingerprint","parent_worker_id":"parent","credential":{"access_token":"access"}}`},
		{"list", func() any { return &WorkerListResult{} }, `{"workers":[{"worker_id":"worker"}]}`},
		{"liveness", func() any { return &WorkerLivenessResult{} }, `{"project_root":"/temporary/project","worker_id":"worker","found":true}`},
	} {
		t.Run(op.name, func(t *testing.T) {
			for _, raw := range []string{"null", "{}"} {
				out := op.fresh()
				if err := json.Unmarshal([]byte(raw), out); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(out, op.fresh()) {
					t.Fatalf("empty response = %#v", out)
				}
			}
			out := op.fresh()
			if err := json.Unmarshal([]byte(op.raw), out); err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(out, op.fresh()) {
				t.Fatal("representative response lost")
			}
		})
	}
	t.Run("workflow_echo_already_requires_match", func(t *testing.T) {
		for _, in := range []struct {
			sent, received string
			bad            bool
		}{{"running", "", true}, {"", "", true}, {"running", "done", true}, {"running", "running", false}} {
			if err := daemonproto.ValidateWorkflowStateEcho(in.sent, daemonproto.WorkflowStateResult{State: in.received}); (err != nil) != in.bad {
				t.Fatalf("echo %q/%q: %v", in.sent, in.received, err)
			}
		}
	})
	t.Run("credential_scope_and_relative_expiry", func(t *testing.T) {
		before := time.Now()
		var out WorkerMintCredentialResult
		if err := json.Unmarshal([]byte(`{"credential":{"access_token":"access","scope_id":"scope","access_token_expires_in":60}}`), &out); err != nil {
			t.Fatal(err)
		}
		if out.Credential.GetScope() != "scope" || out.Credential.AccessTokenExpiry.Before(before.Add(time.Minute)) || out.Credential.AccessTokenExpiry.After(time.Now().Add(time.Minute)) {
			t.Fatalf("credential = %+v", out.Credential)
		}
	})
	for _, method := range []string{"ack", "progress", "output", "complete", "fail", "escalate", "gate_evaluation", "decline", "lease_lost", "deregister"} {
		t.Run("void_"+method, func(t *testing.T) {
			for _, raw := range []string{"null", "{}"} {
				var out any
				if err := json.Unmarshal([]byte(raw), &out); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
