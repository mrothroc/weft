package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func characterizationWorkerHarness(t *testing.T) *servertest.WorkerHarness {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	return servertest.NewWorkerHarness(t)
}
func characterizationWorkerCall(t *testing.T, h *servertest.WorkerHarness, method string, params any) (json.RawMessage, error) {
	t.Helper()
	var raw json.RawMessage
	if r, ok := params.(json.RawMessage); ok {
		raw = r
	} else if params != nil {
		var err error
		raw, err = json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
	}
	return h.Registry.HandleRequest(context.Background(), "characterization", "daemon", method, raw)
}
func characterizationWorkerMust(t *testing.T, h *servertest.WorkerHarness, method string, params any) json.RawMessage {
	t.Helper()
	raw, err := characterizationWorkerCall(t, h, method, params)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return raw
}
func characterizationWorkerError(t *testing.T, err error, code string) {
	t.Helper()
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.Code != code {
		t.Fatalf("error=%v typed=%+v, want %s", err, pe, code)
	}
}
func characterizationWorkerAcquisition(t *testing.T, h *servertest.WorkerHarness, workspaceKind string) (daemonproto.WorkerLeaseResult, map[string]any) {
	t.Helper()
	labels := map[string]string{daemonproto.ExternalEffectWorkspaceKindLabel: workspaceKind}
	if workspaceKind == daemonproto.ExternalEffectWorkspaceTmpdir {
		// Acquisition records each tmpdir run's allocation under the root the
		// worker registers, and refuses a tmpdir registration without one.
		labels[daemonproto.ExternalEffectRuntimeLocatorLabel] = characterizationTmpdirRoot(h)
	}
	characterizationWorkerMust(t, h, "worker_register", hostproto.WorkerRegisterParams{Identity: coreworker.WorkerIdentity{
		Engines: []string{"codex", "engine"}, WorkerID: servertest.WorkerID, Labels: labels,
	}})
	h.SeedTask(json.RawMessage(`{"prompt":"run"}`), executor.TaskContract{}, "codex", nil)
	var lease daemonproto.WorkerLeaseResult
	if err := json.Unmarshal(characterizationWorkerMust(t, h, "worker_lease", daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.RunContractVersion}), &lease); err != nil {
		t.Fatal(err)
	}
	if lease.LeaseToken == "" || lease.TaskID == "" || lease.ExecutionID == "" || lease.LeaseGeneration == "" {
		t.Fatalf("acquisition=%+v", lease)
	}
	return lease, map[string]any{"execution_id": lease.ExecutionID, "lease": executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, "lease_token": lease.LeaseToken}
}

func characterizationTmpdirRoot(h *servertest.WorkerHarness) string {
	return filepath.Join(h.Root, "tmpdir-allocations")
}

func enterCharacterizationCheckedWork(t *testing.T, h *servertest.WorkerHarness, lease daemonproto.WorkerLeaseResult) {
	t.Helper()
	characterizationWorkerMust(t, h, "worker_workflow_state", map[string]any{
		"execution_id": lease.ExecutionID,
		"lease":        executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration},
		"lease_token":  lease.LeaseToken,
		"from":         "claimed",
		"state":        "in_progress",
	})
}

func TestDaemonprotoCharacterization_WorkerRegisteredIngress(t *testing.T) {
	for _, in := range []struct{ name, raw, id string }{
		{"absent", "", servertest.WorkerID}, {"null", "null", servertest.WorkerID}, {"empty_object", "{}", servertest.WorkerID},
		{"missing_id", `{"identity":{}}`, servertest.WorkerID}, {"null_id", `{"identity":{"worker_id":null}}`, servertest.WorkerID},
		{"empty_id", `{"identity":{"worker_id":""}}`, servertest.WorkerID}, {"whitespace_id", `{"identity":{"worker_id":"   "}}`, "   "},
		{"valid", `{"identity":{"worker_id":"worker"}}`, "worker"},
		{"unknown_refused", `{"identity":{"worker_id":"worker"},"unknown":true}`, "worker"},
	} {
		t.Run("register_"+in.name, func(t *testing.T) {
			h := characterizationWorkerHarness(t)
			var before hostproto.WorkerLivenessResult
			raw := characterizationWorkerMust(t, h, "worker_liveness", hostproto.WorkerLivenessParams{ProjectRoot: h.Root})
			if err := json.Unmarshal(raw, &before); err != nil {
				t.Fatal(err)
			}
			if before.Found {
				t.Fatal("pre-register pulse exists")
			}
			if in.name != "valid" {
				_, err := characterizationWorkerCall(t, h, "worker_register", json.RawMessage(in.raw))
				characterizationWorkerError(t, err, "INVALID_PARAMS")
				var pulse hostproto.WorkerLivenessResult
				if err := json.Unmarshal(characterizationWorkerMust(t, h, "worker_liveness", hostproto.WorkerLivenessParams{ProjectRoot: h.Root}), &pulse); err != nil {
					t.Fatal(err)
				}
				if pulse.Found {
					t.Fatalf("refused registration created pulse: %+v", pulse)
				}
				return
			}
			var reg coreworker.RegisterResponse
			if err := json.Unmarshal(characterizationWorkerMust(t, h, "worker_register", json.RawMessage(in.raw)), &reg); err != nil {
				t.Fatal(err)
			}
			if !reg.Accepted || reg.WorkerID != in.id || reg.HeartbeatInterval != 30*time.Second {
				t.Fatalf("register=%+v", reg)
			}
			var pulse hostproto.WorkerLivenessResult
			if err := json.Unmarshal(characterizationWorkerMust(t, h, "worker_liveness", hostproto.WorkerLivenessParams{ProjectRoot: h.Root}), &pulse); err != nil {
				t.Fatal(err)
			}
			// A persisted attributed pulse requires the backend's registered flag.
			if !pulse.Found || pulse.WorkerID != in.id || pulse.LastSeen == nil {
				t.Fatalf("registered pulse=%+v", pulse)
			}
		})
	}
	for _, method := range []string{"worker_heartbeat", "worker_deregister", "worker_lease"} {
		for _, in := range []struct{ name, raw string }{{"absent", ""}, {"null", "null"}, {"empty_object", "{}"}, {"ignored_scalar", "42"}, {"ignored_unknown", `{"unknown":true}`}} {
			t.Run(method+"_"+in.name, func(t *testing.T) {
				h := characterizationWorkerHarness(t)
				raw, err := characterizationWorkerCall(t, h, method, json.RawMessage(in.raw))
				if method == "worker_lease" {
					characterizationWorkerError(t, err, daemonproto.CodeInvalidParams)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if method == "worker_heartbeat" {
					var out coreworker.HeartbeatResponse
					if err := json.Unmarshal(raw, &out); err != nil {
						t.Fatal(err)
					}
					if !out.OK || out.ServerTime.IsZero() || len(out.LostLeases) != 0 {
						t.Fatalf("heartbeat=%+v", out)
					}
				} else if string(raw) != "{}" {
					t.Fatalf("deregister=%s, want {}", raw)
				}
				var pulse hostproto.WorkerLivenessResult
				if err := json.Unmarshal(characterizationWorkerMust(t, h, "worker_liveness", hostproto.WorkerLivenessParams{ProjectRoot: h.Root}), &pulse); err != nil {
					t.Fatal(err)
				}
				if pulse.Found {
					t.Fatal("unregistered handler created pulse")
				}
			})
		}
	}
	for _, method := range []string{"worker_ack", "worker_progress", "worker_output", "worker_complete", "worker_fail", "worker_escalate"} {
		for _, in := range []struct{ name, raw string }{{"absent", ""}, {"null", "null"}, {"missing", "{}"}, {"empty", `{"lease_token":""}`}, {"null_token", `{"lease_token":null}`}} {
			t.Run(method+"_"+in.name, func(t *testing.T) {
				h := characterizationWorkerHarness(t)
				_, err := characterizationWorkerCall(t, h, method, json.RawMessage(in.raw))
				characterizationWorkerError(t, err, "INVALID_PARAMS")
			})
		}
	}
	for _, in := range []struct{ name, method, raw, code string }{
		{"audit_missing_id", "worker_gate_evaluation", `{"record":{}}`, "INVALID_PARAMS"},
		{"workflow_missing_from", "worker_workflow_state", `{"lease_token":"","state":"claimed"}`, "INVALID_PARAMS"},
		{"workflow_null_from", "worker_workflow_state", `{"from":null,"lease_token":"","state":"claimed"}`, "INVALID_PARAMS"},
		{"workflow_empty_token", "worker_workflow_state", `{"from":"","lease_token":"","state":"claimed"}`, "INVALID_PARAMS"},
		{"renew_missing", "worker_renew", `{}`, "INVALID_PARAMS"},
		{"renew_empty_nested_token", "worker_renew", `{"execution_id":"execution","lease":{"lease_token":"","lease_generation":"generation"}}`, "INVALID_PARAMS"},
		{"decline_missing", "worker_decline", `{}`, "INVALID_PARAMS"},
		{"decline_empty_nested_token", "worker_decline", `{"execution_id":"execution","lease":{"lease_token":"","lease_generation":"generation"}}`, "INVALID_PARAMS"},
		{"workspace_hold_missing_generation", "worker_hold_workspace_recovery", `{"execution_id":"execution","lease":{"lease_token":"token"},"reason":"tmpdir_uncovered_changes","runtime_locator":"/tmp/allocation"}`, "INVALID_PARAMS"},
		{"workspace_hold_invalid_reason", "worker_hold_workspace_recovery", `{"execution_id":"execution","lease":{"lease_token":"token","lease_generation":"1"},"reason":"uncovered changes","runtime_locator":"/tmp/allocation"}`, "INVALID_PARAMS"},
		{"workspace_hold_invalid_locator", "worker_hold_workspace_recovery", `{"execution_id":"execution","lease":{"lease_token":"token","lease_generation":"1"},"reason":"tmpdir_uncovered_changes","runtime_locator":"relative"}`, "INVALID_PARAMS"},
		{"loss_missing", "worker_lease_lost", `{}`, "INVALID_PARAMS"},
		{"loss_empty_nested_token", "worker_lease_lost", `{"loss":{"execution_id":"execution","task_id":"item","lease":{"lease_token":""},"reason":"expired"}}`, "INVALID_PARAMS"},
		{"liveness_missing", "worker_liveness", `{}`, "INVALID_PARAMS"},
		{"register_string_type", "worker_register", `{"identity":{"worker_id":42}}`, "INVALID_PARAMS"},
	} {
		t.Run(in.name, func(t *testing.T) {
			h := characterizationWorkerHarness(t)
			_, err := characterizationWorkerCall(t, h, in.method, json.RawMessage(in.raw))
			characterizationWorkerError(t, err, in.code)
		})
	}
	// AC 9: the local worker_list read surface is now served. Pin its
	// typed plain response instead of asserting the obsolete absence.
	t.Run("local_worker_list", func(t *testing.T) {
		h := characterizationWorkerHarness(t)
		raw, err := characterizationWorkerCall(t, h, "worker_list", json.RawMessage(`null`))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = hostproto.DecodeWorkerListResult(raw, false); err != nil {
			t.Fatal(err)
		}
	})
	for _, method := range []string{"worker_mint_credential", "worker_revoke_credential", "worker_refresh", "worker_refresh_stored", "worker_derive_root_credential"} {
		t.Run("absent_method_"+method, func(t *testing.T) {
			h := characterizationWorkerHarness(t)
			_, err := characterizationWorkerCall(t, h, method, json.RawMessage(`{}`))
			characterizationWorkerError(t, err, "NOT_FOUND")
			var pe *transport.ProtocolError
			errors.As(err, &pe)
			if pe.Details["error_kind"] != "method_not_found" {
				t.Fatalf("details=%v", pe.Details)
			}
		})
	}
	for _, method := range []string{"worker_ack", "worker_progress", "worker_output", "worker_complete", "worker_fail", "worker_escalate", "worker_gate_evaluation", "worker_workflow_state", "worker_renew", "worker_decline", "worker_hold_workspace_recovery", "worker_lease_lost"} {
		t.Run("valid_"+method, func(t *testing.T) {
			h := characterizationWorkerHarness(t)
			workspaceKind := ""
			if method == "worker_hold_workspace_recovery" {
				workspaceKind = daemonproto.ExternalEffectWorkspaceTmpdir
			}
			lease, params := characterizationWorkerAcquisition(t, h, workspaceKind)
			if method != "worker_ack" && method != "worker_decline" && method != "worker_lease_lost" {
				characterizationWorkerMust(t, h, "worker_ack", params)
			}
			if method == "worker_gate_evaluation" || method == "worker_renew" || method == "worker_decline" || method == "worker_hold_workspace_recovery" {
				delete(params, "lease_token")
			}
			switch method {
			case "worker_escalate":
				params["event"] = executor.EscalationEvent{TaskID: lease.TaskID, Reason: executor.EscalationReasonHumanReviewRequest, Question: "Choose the next step", Options: []string{"Continue", "continue", "Continue", "Stop: preserve files"}}
			case "worker_gate_evaluation":
				params["record"] = map[string]any{"task_id": lease.TaskID, "gate_name": "gate", "engine": "engine", "attempt": 1, "passed": true}
			case "worker_workflow_state":
				params["from"] = ""
				params["state"] = "claimed"
			case "worker_hold_workspace_recovery":
				params["reason"] = "tmpdir_uncovered_changes"
				allocation, err := executor.TmpdirAllocationPath(characterizationTmpdirRoot(h), executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration})
				if err != nil {
					t.Fatal(err)
				}
				params["runtime_locator"] = allocation
				params["lease"] = executor.LeaseRef{Token: lease.LeaseToken, Generation: "wrong"}
				_, err = characterizationWorkerCall(t, h, method, params)
				characterizationWorkerError(t, err, "INVALID_PARAMS")
				params["lease"] = executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
				characterizationWorkerMust(t, h, method, params) // The invocation below must replay the same hold.
			case "worker_lease_lost":
				params = map[string]any{"loss": executor.LeaseLoss{ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, Reason: executor.LeaseLossExpired}}
			}
			if method == "worker_complete" {
				enterCharacterizationCheckedWork(t, h, lease)
			}
			raw := characterizationWorkerMust(t, h, method, params)
			if method == "worker_escalate" {
				store, err := daemonesc.NewStore(filepath.Join(h.Root, ".weft", "daemon.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = store.Close() }()
				rows, err := store.ListAllEscalations(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				want := []string{"Continue", "continue", "Continue", "Stop: preserve files", "investigate manually"}
				if len(rows) != 1 || rows[0].TaskID != lease.TaskID || rows[0].Question != "Choose the next step" || !slices.Equal(rows[0].Options, want) {
					t.Fatalf("registered ingress lost escalation options: rows=%+v, want options=%q", rows, want)
				}
			}
			switch method {
			case "worker_renew":
				var renewal coreworker.LeaseRenewal
				if err := json.Unmarshal(raw, &renewal); err != nil {
					t.Fatal(err)
				}
				if renewal.Lease.Token != lease.LeaseToken || renewal.Lease.Generation != lease.LeaseGeneration || renewal.ServerTime.IsZero() || !renewal.ExpiresAt.After(renewal.ServerTime) {
					t.Fatalf("renewal=%+v", renewal)
				}
			case "worker_workflow_state":
				var echo daemonproto.WorkflowStateResult
				if err := json.Unmarshal(raw, &echo); err != nil {
					t.Fatal(err)
				}
				if echo.State != "claimed" {
					t.Fatalf("echo=%+v", echo)
				}
			default:
				if len(raw) != 0 && string(raw) != "null" {
					t.Fatalf("void result=%s", raw)
				}
			}
			if method == "worker_complete" || method == "worker_fail" || method == "worker_escalate" {
				for _, variant := range []string{"missing", "empty", "null"} {
					t.Run("duplicate_"+variant, func(t *testing.T) {
						delete(params, "lease_token")
						switch variant {
						case "empty":
							params["lease_token"] = ""
						case "null":
							params["lease_token"] = nil
						}
						_, err := characterizationWorkerCall(t, h, method, params)
						characterizationWorkerError(t, err, "INVALID_PARAMS")
					})
				}
			}
		})
	}
	t.Run("bound_legacy_gate_alias", func(t *testing.T) {
		h := characterizationWorkerHarness(t)
		lease, params := characterizationWorkerAcquisition(t, h, "")
		characterizationWorkerMust(t, h, "worker_ack", params)
		params["record"] = map[string]any{"TaskID": lease.TaskID, "GateName": "gate", "engine": "engine", "attempt": 1, "passed": true}
		delete(params, "lease_token")
		_, err := characterizationWorkerCall(t, h, "worker_gate_evaluation", params)
		characterizationWorkerError(t, err, "INVALID_PARAMS")
		var pe *transport.ProtocolError
		if !errors.As(err, &pe) || pe.Details["error_kind"] != "strict_json_upgrade_required" {
			t.Fatalf("legacy payload must upgrade: %v", err)
		}
	})
}
