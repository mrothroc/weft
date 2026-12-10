package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func TestWorkerRegisteredIngress_RequiredIdentifiers(t *testing.T) {
	for _, op := range []struct{ method, field string }{
		{"worker_register", "identity.worker_id"}, {"worker_ack", "lease_token"}, {"worker_progress", "lease_token"}, {"worker_output", "lease_token"}, {"worker_complete", "lease_token"}, {"worker_fail", "lease_token"}, {"worker_escalate", "lease_token"}, {"worker_gate_evaluation", "record.task_id"}, {"worker_workflow_state", "lease_token"}, {"worker_renew", "lease.lease_token"}, {"worker_decline", "lease.lease_token"},
		{"worker_hold_workspace_recovery", "lease.lease_token"},
	} {
		t.Run(op.method, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
			root := t.TempDir()
			blocked := filepath.Join(root, "blocked")
			if err := os.WriteFile(blocked, []byte("unavailable store parent"), 0600); err != nil {
				t.Fatal(err)
			}
			p, err := weftlocal.New(filepath.Join(blocked, "database.db"), weftlocal.WithProjectRoot(root))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = p.Close() })
			r := pluginserver.NewRegistry()
			pluginserver.RegisterDaemonWorkerHandlers(r, p)
			for _, in := range []struct{ name, raw string }{{"absent", ""}, {"null", "null"}, {"missing", "{}"}, {"empty", `{"identity":{"worker_id":""},"lease_token":"","lease":{"lease_token":""},"record":{"task_id":""}}`}, {"null_field", `{"identity":{"worker_id":null},"lease_token":null,"lease":{"lease_token":null},"record":{"task_id":null}}`}} {
				if in.name == "empty" || in.name == "null_field" {
					value := `""`
					if in.name == "null_field" {
						value = "null"
					}
					switch op.field {
					case "identity.worker_id":
						in.raw = `{"identity":{"worker_id":` + value + `}}`
					case "record.task_id":
						in.raw = `{"record":{"task_id":` + value + `}}`
					case "lease.lease_token":
						in.raw = `{"lease":{"lease_token":` + value + `}}`
					default:
						in.raw = `{"lease_token":` + value + `}`
					}
				}
				t.Run(in.name, func(t *testing.T) {
					_, err := r.HandleRequest(context.Background(), "contract", "daemon", op.method, json.RawMessage(in.raw))
					var pe *transport.ProtocolError
					if !errors.As(err, &pe) || pe.Code != daemonproto.CodeInvalidParams || !strings.Contains(pe.Message, op.field) {
						t.Fatalf("error=%v, want INVALID_PARAMS naming %s before store resolution", err, op.field)
					}
					files, err := os.ReadDir(root)
					if err != nil {
						t.Fatal(err)
					}
					if len(files) != 1 || files[0].Name() != "blocked" {
						t.Fatalf("malformed request created artifacts: %v", files)
					}
					data, err := os.ReadFile(blocked)
					if err != nil || string(data) != "unavailable store parent" {
						t.Fatalf("store parent changed: %s error=%v", data, err)
					}
				})
			}
			// Preserve the old union as an explicit schema-refusal specimen. It
			// must fail before resolving the deliberately unavailable store.
			union := json.RawMessage(`{"identity":{"worker_id":""},"lease_token":"","lease":{"lease_token":""},"record":{"task_id":""}}`)
			_, schemaErr := r.HandleRequest(context.Background(), "contract", "daemon", op.method, union)
			var strict *transport.ProtocolError
			if !errors.As(schemaErr, &strict) || strict.Code != daemonproto.CodeInvalidParams || strict.Details["error_kind"] != "strict_json_upgrade_required" || strict.Details["rule"] == nil {
				t.Fatalf("union must require upgrade: %v", schemaErr)
			}
			files, readErr := os.ReadDir(root)
			if readErr != nil || len(files) != 1 || files[0].Name() != "blocked" {
				t.Fatalf("schema refusal touched store: %v %v", files, readErr)
			}
			_, err = r.HandleRequest(context.Background(), "contract", "daemon", "worker_heartbeat", nil)
			characterizationWorkerError(t, err, hostproto.CodeStorageInitFailed)
		})
	}
}

func TestWorkerRegisteredIngress_BlankRegister(t *testing.T) {
	for _, raw := range []string{"", `null`, `{}`, `{"identity":null}`, `{"identity":{}}`, `{"identity":{"worker_id":null}}`, `{"identity":{"worker_id":""}}`, `{"identity":{"worker_id":"  "}}`} {
		t.Run(raw, func(t *testing.T) {
			h := characterizationWorkerHarness(t)
			_, err := characterizationWorkerCall(t, h, "worker_register", json.RawMessage(raw))
			characterizationWorkerError(t, err, "INVALID_PARAMS")
			var pulse hostproto.WorkerLivenessResult
			if err := json.Unmarshal(characterizationWorkerMust(t, h, "worker_liveness", hostproto.WorkerLivenessParams{ProjectRoot: h.Root}), &pulse); err != nil {
				t.Fatal(err)
			}
			if pulse.Found || pulse.WorkerID != "" || pulse.LastSeen != nil {
				t.Fatalf("blank register created attributed pulse: %+v", pulse)
			}
			characterizationWorkerMust(t, h, "worker_register", json.RawMessage(`{"identity":{"worker_id":"worker"}}`))
			_, err = characterizationWorkerCall(t, h, "worker_register", json.RawMessage(raw))
			characterizationWorkerError(t, err, "INVALID_PARAMS")
			if err := json.Unmarshal(characterizationWorkerMust(t, h, "worker_liveness", hostproto.WorkerLivenessParams{ProjectRoot: h.Root}), &pulse); err != nil {
				t.Fatal(err)
			}
			if !pulse.Found || pulse.WorkerID != "worker" {
				t.Fatalf("invalid re-register changed pulse: %+v", pulse)
			}
		})
	}
}

func TestWorkerRegisteredIngress_NoArgumentMethods(t *testing.T) {
	h := characterizationWorkerHarness(t)
	for _, method := range []string{"worker_heartbeat", "worker_deregister", "worker_lease"} {
		for _, in := range []struct{ name, raw string }{{"absent", ""}, {"null", "null"}, {"empty", "{}"}, {"ignored", "42"}} {
			t.Run(method+"_"+in.name, func(t *testing.T) {
				_, err := characterizationWorkerCall(t, h, method, json.RawMessage(in.raw))
				if method == "worker_lease" {
					characterizationWorkerError(t, err, daemonproto.CodeInvalidParams)
				} else if err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestWorkerRegisteredIngress_ExistingValidation(t *testing.T) {
	for _, in := range []struct{ name, method, raw string }{{"loss", "worker_lease_lost", `{"loss":{"execution_id":"execution","task_id":"item","lease":{"lease_token":""},"reason":"expired"}}`}, {"liveness", "worker_liveness", `{"project_root":""}`}, {"workflow_from", "worker_workflow_state", `{"lease_token":"token","state":"claimed"}`}, {"workflow_null_from", "worker_workflow_state", `{"lease_token":"token","from":null,"state":"claimed"}`}} {
		t.Run(in.name, func(t *testing.T) {
			h := characterizationWorkerHarness(t)
			_, err := characterizationWorkerCall(t, h, in.method, json.RawMessage(in.raw))
			characterizationWorkerError(t, err, "INVALID_PARAMS")
		})
	}
}

func TestWorkerRegisteredIngress_TerminalRedeliveryRequiresToken(t *testing.T) {
	for _, method := range []string{"worker_complete", "worker_fail", "worker_escalate"} {
		t.Run(method, func(t *testing.T) {
			h := characterizationWorkerHarness(t)
			lease, params := characterizationWorkerAcquisition(t, h, "")
			characterizationWorkerMust(t, h, "worker_ack", params)
			if method == "worker_complete" {
				enterCharacterizationCheckedWork(t, h, lease)
			}
			characterizationWorkerMust(t, h, method, params)
			before, err := h.TaskSvc.Get(context.Background(), lease.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			var progressCount, statusCount int
			if err := h.Store.DB().QueryRow("SELECT COUNT(*) FROM task_progress").Scan(&progressCount); err != nil {
				t.Fatal(err)
			}
			if err := h.Store.DB().QueryRow("SELECT COUNT(*) FROM task_status_log").Scan(&statusCount); err != nil {
				t.Fatal(err)
			}
			var queueStatus string
			if err := h.Store.DB().QueryRow("SELECT status FROM task_queue WHERE task_id = ?", lease.TaskID).Scan(&queueStatus); err != nil {
				t.Fatal(err)
			}
			for _, variant := range []string{"missing", "empty", "null"} {
				t.Run(variant, func(t *testing.T) {
					delete(params, "lease_token")
					switch variant {
					case "empty":
						params["lease_token"] = ""
					case "null":
						params["lease_token"] = nil
					}
					_, err := characterizationWorkerCall(t, h, method, params)
					characterizationWorkerError(t, err, "INVALID_PARAMS")
					after, err := h.TaskSvc.Get(context.Background(), lease.TaskID)
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(before, after) {
						t.Fatal("malformed duplicate changed terminal task")
					}
					var progressAfter, statusAfter int
					if err := h.Store.DB().QueryRow("SELECT COUNT(*) FROM task_progress").Scan(&progressAfter); err != nil {
						t.Fatal(err)
					}
					if err := h.Store.DB().QueryRow("SELECT COUNT(*) FROM task_status_log").Scan(&statusAfter); err != nil {
						t.Fatal(err)
					}
					var queueAfter string
					if err := h.Store.DB().QueryRow("SELECT status FROM task_queue WHERE task_id = ?", lease.TaskID).Scan(&queueAfter); err != nil {
						t.Fatal(err)
					}
					if progressAfter != progressCount || statusAfter != statusCount || queueAfter != queueStatus {
						t.Fatal("malformed duplicate changed progress, status history or queue")
					}
				})
			}
		})
	}
}
