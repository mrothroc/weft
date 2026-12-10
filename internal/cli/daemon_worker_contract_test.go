package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func TestPluginWorkerBackend_LeaseResponseContract(t *testing.T) {
	withProcessRecoveryFakeIdentity(t)
	for _, in := range []struct {
		name, raw, field string
		noWork           bool
	}{
		{"token_only", `{"lease_token":"token"}`, "task_id", false},
		{"id_only", `{"task_id":"item"}`, "lease_token", false},
		{"null_token", `{"lease_token":null,"task_id":"item"}`, "lease_token", false},
		{"both_empty", `{"lease_token":"","task_id":""}`, "", true},
		{"empty_object", "{}", "", true}, {"absent_result", "", "", true}, {"null_result", "null", "", true},
		{"legacy_full", `{"lease_token":"token","task_id":"item"}`, "run_contract_version", false},
	} {
		t.Run(in.name, func(t *testing.T) {
			tr := &characterizationDaemonTransport{response: &plugin.Response{Result: json.RawMessage(in.raw)}}
			backend := &pluginWorkerBackend{router: characterizationDaemonRouter(tr)}
			lease, err := backend.LeaseTask(context.Background())
			switch {
			case in.field != "":
				var pe *plugin.ProtocolError
				if lease != nil || !errors.As(err, &pe) || pe.Code != daemonproto.CodeInternal || pe.ErrorKind() != daemonproto.ErrorKindMalformedLease || !strings.Contains(pe.Message, in.field) {
					t.Fatalf("partial lease refusal missing: lease=%+v error=%v", lease, err)
				}
			case in.noWork:
				if lease != nil || !errors.Is(err, executor.ErrNoTasks) {
					t.Fatalf("no-work lease=%+v error=%v", lease, err)
				}
			default:
				if err != nil || lease == nil || lease.LeaseToken != "token" || lease.TaskID != "item" || lease.LeaseGeneration != "" {
					t.Fatalf("legacy lease=%+v error=%v", lease, err)
				}
			}
		})
	}
}

func TestPluginWorkerBackend_ResponseEnvelope(t *testing.T) {
	for _, name := range []string{"nil_response", "provider_error", "opaque_void_result", "transport_error"} {
		t.Run(name, func(t *testing.T) {
			tr := &characterizationDaemonTransport{response: &plugin.Response{Result: json.RawMessage(`42`)}}
			pe := &plugin.ProtocolError{Code: "INVALID_PARAMS", Message: "bad", Details: map[string]any{"error_kind": "field", "field": "lease_token"}}
			switch name {
			case "nil_response":
				tr.response = nil
			case "provider_error":
				tr.response = &plugin.Response{Error: pe}
			case "transport_error":
				tr.err = context.DeadlineExceeded
			}
			b := &pluginWorkerBackend{router: characterizationDaemonRouter(tr)}
			err := b.routeDirect(context.Background(), "worker_ack", nil, nil)
			switch name {
			case "nil_response":
				var got *plugin.ProtocolError
				if !errors.As(err, &got) || got.Code != daemonproto.CodeInternal || got.ErrorKind() != daemonproto.ErrorKindNilDaemonResponse || !strings.Contains(got.Message, "worker_ack") {
					t.Fatalf("error=%v", err)
				}
			case "provider_error":
				if err != pe {
					t.Fatalf("error=%v", err)
				}
			case "transport_error":
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("error=%v", err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	t.Run("lease_destination_type", func(t *testing.T) {
		b := &pluginWorkerBackend{router: characterizationDaemonRouter(&characterizationDaemonTransport{response: &plugin.Response{Result: json.RawMessage(`{}`)}})}
		for _, out := range []any{nil, (*coreproto.WorkerLeaseResult)(nil), &struct{}{}} {
			err := b.routeDirect(context.Background(), "worker_lease", nil, out)
			var pe *plugin.ProtocolError
			if !errors.As(err, &pe) || pe.Code != daemonproto.CodeInternal {
				t.Fatalf("destination %T error=%v", out, err)
			}
		}
	})
}

func TestTaskWatchDaemonInvoke_ResponseEnvelope(t *testing.T) {
	for _, name := range []string{"nil_response", "provider_error", "success_bytes", "transport_error"} {
		t.Run(name, func(t *testing.T) {
			tr := &characterizationDaemonTransport{response: &plugin.Response{Result: json.RawMessage(` { "opaque": true } `)}}
			pe := &plugin.ProtocolError{Code: "INVALID_PARAMS", Message: "bad", Details: map[string]any{"error_kind": "field", "field": "lease_token"}}
			switch name {
			case "nil_response":
				tr.response = nil
			case "provider_error":
				tr.response = &plugin.Response{Error: pe}
			case "transport_error":
				tr.err = context.DeadlineExceeded
			}
			caps := capability.New()
			caps.Register(capability.Capability{Name: "storage:cloud", Source: "characterization", Trust: capability.TrustCloud})
			router := characterizationDaemonRouter(tr)
			provider, _ := router.Manager().GetPlugin("characterization")
			provider.Discovered.Manifest.Components = plugin.NewComponentMap(map[string]*plugin.Component{
				"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "daemon:worker-fleet", Trust: "cloud"}}},
			})
			invoke, err := newTaskWatchDaemonInvokeFor(fakeTaskWatchHost{caps: caps, router: router})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := invoke(context.Background(), "status", nil)
			switch name {
			case "nil_response":
				var got *plugin.ProtocolError
				if raw != nil || !errors.As(err, &got) || got.ErrorCode() != daemonproto.CodeInternal || got.ErrorKind() != daemonproto.ErrorKindNilDaemonResponse || !strings.Contains(got.Message, "status") {
					t.Fatalf("result=%s error=%v", raw, err)
				}
			case "provider_error":
				if err != pe {
					t.Fatalf("error=%v", err)
				}
			case "transport_error":
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("error=%v", err)
				}
			default:
				if err != nil || string(raw) != string(tr.response.Result) {
					t.Fatalf("result=%s error=%v", raw, err)
				}
			}
			if tr.request == nil || tr.request.Method != "status" {
				t.Fatalf("request=%+v", tr.request)
			}
		})
	}
}
