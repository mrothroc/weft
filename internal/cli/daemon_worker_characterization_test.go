package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

type characterizationDaemonTransport struct {
	response *plugin.Response
	err      error
	request  *plugin.Request
}

func (tr *characterizationDaemonTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	tr.request = req
	if tr.err == nil && tr.response != nil && tr.response.Error == nil && (req.Method == public.MethodWorkerLease || req.Method == daemonproto.MethodWorkerResolveRunBinding) {
		var result, params map[string]json.RawMessage
		if json.Unmarshal(tr.response.Result, &result) == nil && result != nil && result["run_contract_version"] != nil && json.Unmarshal(req.Params, &params) == nil {
			result["process_drain_version"], result["process_host"] = params["process_drain_version"], params["process_host"]
			raw, err := json.Marshal(result)
			if err != nil {
				return nil, err
			}
			response := *tr.response
			response.Result = raw
			return &response, nil
		}
	}
	return tr.response, tr.err
}
func (*characterizationDaemonTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (*characterizationDaemonTransport) Close() error { return nil }
func characterizationDaemonRouter(tr *characterizationDaemonTransport) *plugin.ComponentRouter {
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("characterization", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "characterization", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: public.CapabilityProcessDrainRecovery}}}})}}, Transport: tr, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
	return plugin.NewComponentRouter(pm)
}

func TestDaemonprotoCharacterization_PluginWorkerIngress(t *testing.T) {
	withProcessRecoveryFakeIdentity(t)
	for _, in := range []struct {
		name, raw, token, id string
		noWork               bool
	}{
		{"empty_result", "", "", "", true}, {"null_result", "null", "", "", true}, {"empty_object", "{}", "", "", true},
		{"both_empty", `{"lease_token":"","task_id":""}`, "", "", true},
		{"token_only", `{"lease_token":"token"}`, "token", "", false},
		{"id_only", `{"task_id":"item"}`, "", "item", false},
		{"legacy_full", `{"lease_token":"token","task_id":"item","unknown":true}`, "token", "item", false},
	} {
		t.Run(in.name, func(t *testing.T) {
			tr := &characterizationDaemonTransport{response: &plugin.Response{Result: json.RawMessage(in.raw)}}
			backend := &pluginWorkerBackend{router: characterizationDaemonRouter(tr)}
			lease, err := backend.LeaseTask(context.Background())
			if in.noWork {
				if !errors.Is(err, executor.ErrNoTasks) || lease != nil {
					t.Fatalf("lease=%+v error=%v", lease, err)
				}
			} else if in.token == "" || in.id == "" || in.name == "legacy_full" {
				var pe *plugin.ProtocolError
				if lease != nil || !errors.As(err, &pe) || pe.Code != daemonproto.CodeInternal || pe.ErrorKind() != daemonproto.ErrorKindMalformedLease {
					t.Fatalf("partial lease=%+v error=%v", lease, err)
				}
			} else {
				if err != nil || lease == nil {
					t.Fatalf("lease=%+v error=%v", lease, err)
				}
				if lease.LeaseToken != in.token || lease.TaskID != in.id || lease.LeaseGeneration != "" || lease.ExecutionID != "" || lease.LeaseTimeout != 0 {
					t.Fatalf("lease=%+v", lease)
				}
			}
			if tr.request == nil || tr.request.Method != "worker_lease" || tr.request.Component != "daemon" {
				t.Fatalf("routed request=%+v", tr.request)
			}
		})
	}

	for _, method := range []string{"register", "heartbeat"} {
		for _, in := range []struct{ name, raw string }{{"absent_result", ""}, {"null_result", "null"}, {"empty_object", "{}"}} {
			t.Run(method+"_"+in.name, func(t *testing.T) {
				tr := &characterizationDaemonTransport{response: &plugin.Response{Result: json.RawMessage(in.raw)}}
				backend := &pluginWorkerBackend{router: characterizationDaemonRouter(tr)}
				if method == "register" {
					reg, err := backend.Register(context.Background(), coreworker.WorkerIdentity{})
					if err != nil || reg.WorkerID != "" || reg.Accepted || reg.HeartbeatInterval != 0 {
						t.Fatalf("register=%+v error=%v", reg, err)
					}
					if string(tr.request.Params) != `{"identity":{"worker_id":"","engines":null,"max_parallel":0,"version":""}}` {
						t.Fatalf("register params=%s", tr.request.Params)
					}
				} else {
					heartbeat, err := backend.Heartbeat(context.Background())
					if err != nil || heartbeat.OK || !heartbeat.ServerTime.IsZero() || len(heartbeat.LostLeases) != 0 {
						t.Fatalf("heartbeat=%+v error=%v", heartbeat, err)
					}
					if len(tr.request.Params) != 0 {
						t.Fatalf("heartbeat params=%s", tr.request.Params)
					}
				}
			})
		}
	}

	t.Run("nil_response_is_error", func(t *testing.T) {
		backend := &pluginWorkerBackend{router: characterizationDaemonRouter(&characterizationDaemonTransport{})}
		lease, err := backend.LeaseTask(context.Background())
		if lease != nil || err == nil || !strings.Contains(err.Error(), "returned nil response") {
			t.Fatalf("lease=%+v error=%v", lease, err)
		}
	})
	for _, code := range []string{"NO_TASKS", "no_tasks", "NO_TASK", "QUEUE_EMPTY", "queue_empty"} {
		t.Run("no_work_code_"+code, func(t *testing.T) {
			backend := &pluginWorkerBackend{router: characterizationDaemonRouter(&characterizationDaemonTransport{response: &plugin.Response{Error: &plugin.ProtocolError{Code: code, Message: "empty"}}})}
			lease, err := backend.LeaseTask(context.Background())
			if code == "no_tasks" || code == "queue_empty" {
				var pe *plugin.ProtocolError
				if lease != nil || !errors.As(err, &pe) || pe.Code != code || errors.Is(err, executor.ErrNoTasks) {
					t.Fatalf("lease=%+v error=%v, want preserved lowercase protocol error", lease, err)
				}
			} else if lease != nil || !errors.Is(err, executor.ErrNoTasks) {
				t.Fatalf("lease=%+v error=%v", lease, err)
			}
		})
	}
	t.Run("typed_protocol_details_preserved", func(t *testing.T) {
		pe := &plugin.ProtocolError{Code: "INVALID_PARAMS", Message: "bad input", Details: map[string]any{"error_kind": "field", "field": "lease_token"}}
		backend := &pluginWorkerBackend{router: characterizationDaemonRouter(&characterizationDaemonTransport{response: &plugin.Response{Error: pe}})}
		_, err := backend.LeaseTask(context.Background())
		var got *plugin.ProtocolError
		if !errors.As(err, &got) || got != pe || got.Details["field"] != "lease_token" {
			t.Fatalf("error=%v typed=%+v", err, got)
		}
	})
	t.Run("invalid_result_json", func(t *testing.T) {
		backend := &pluginWorkerBackend{router: characterizationDaemonRouter(&characterizationDaemonTransport{response: &plugin.Response{Result: json.RawMessage(`{"lease_token":1}`)}})}
		lease, err := backend.LeaseTask(context.Background())
		if lease != nil || err == nil {
			t.Fatalf("lease=%+v error=%v", lease, err)
		}
	})
	t.Run("void_ack_ignores_result", func(t *testing.T) {
		tr := &characterizationDaemonTransport{response: &plugin.Response{Result: json.RawMessage(`42`)}}
		backend := &pluginWorkerBackend{router: characterizationDaemonRouter(tr)}
		if err := backend.AckTask(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		if string(tr.request.Params) != `{"lease_token":""}` {
			t.Fatalf("params=%s", tr.request.Params)
		}
	})
}

func TestDaemonprotoCharacterization_WorkerRenewalConsumer(t *testing.T) {
	ref := executor.LeaseRef{Token: "token", Generation: "generation"}
	ctx := executor.WithLeaseBinding(context.Background(), executor.LeaseBinding{ExecutionID: "execution", TaskID: "item", Lease: ref})
	for _, in := range []struct {
		name, raw string
		valid     bool
	}{
		{"absent", "", false}, {"null", "null", false}, {"empty_object", "{}", false},
		{"lease_only", `{"lease":{"lease_token":"token","lease_generation":"generation"}}`, false},
		{"wrong_lease", `{"lease":{"lease_token":"other","lease_generation":"generation"},"server_time":"2026-01-02T03:04:05Z","expires_at":"2026-01-02T03:05:05Z"}`, false},
		{"finite_authority", `{"lease":{"lease_token":"token","lease_generation":"generation"},"server_time":"2026-01-02T03:04:05Z","expires_at":"2026-01-02T03:05:05Z"}`, true},
	} {
		t.Run(in.name, func(t *testing.T) {
			tr := &characterizationDaemonTransport{response: &plugin.Response{Result: json.RawMessage(in.raw)}}
			backend := &pluginWorkerBackend{router: characterizationDaemonRouter(tr)}
			ack, err := backend.RenewLease(ctx, ref)
			if in.valid {
				if err != nil || ack.Lease != ref {
					t.Fatalf("ack=%+v error=%v", ack, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "no matching finite authority") {
				t.Fatalf("ack=%+v error=%v", ack, err)
			}
			if tr.request == nil || tr.request.Method != "worker_renew" {
				t.Fatalf("request=%+v", tr.request)
			}
		})
	}
}

func TestDaemonprotoCharacterization_TaskWatchInvoke(t *testing.T) {
	for _, name := range []string{"nil_response_error", "success_bytes", "typed_error_preserved", "transport_error"} {
		t.Run(name, func(t *testing.T) {
			tr := &characterizationDaemonTransport{response: &plugin.Response{Result: json.RawMessage(` { "opaque": true } `)}}
			pe := &plugin.ProtocolError{Code: "INVALID_PARAMS", Message: "bad input", Details: map[string]any{"error_kind": "field"}}
			switch name {
			case "nil_response_error":
				tr.response = nil
			case "typed_error_preserved":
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

			result, err := invoke(context.Background(), "status", nil)
			switch name {
			case "nil_response_error":
				var got *plugin.ProtocolError
				if !errors.As(err, &got) || got.Code != daemonproto.CodeInternal || got.ErrorKind() != daemonproto.ErrorKindNilDaemonResponse {
					t.Fatalf("error=%v", err)
				}
			case "success_bytes":
				if err != nil || string(result) != string(tr.response.Result) {
					t.Fatalf("result=%s error=%v", result, err)
				}
			case "typed_error_preserved":
				var got *plugin.ProtocolError
				if !errors.As(err, &got) || got != pe || got.Details["error_kind"] != "field" {
					t.Fatalf("error=%v typed=%+v", err, got)
				}
			case "transport_error":
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("error=%v", err)
				}
			}
			if tr.request == nil || tr.request.Method != "status" {
				t.Fatalf("request=%+v", tr.request)
			}
		})
	}
}
