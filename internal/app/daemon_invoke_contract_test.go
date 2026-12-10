package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func TestNewDaemonInvoke_ResponseEnvelope(t *testing.T) {
	for _, name := range []string{"nil_response", "provider_error", "success_bytes", "transport_error", "nil_router"} {
		t.Run(name, func(t *testing.T) {
			tr := &characterizationInvokeTransport{response: &plugin.Response{Result: json.RawMessage(` { "opaque": true } `)}}
			pe := &plugin.ProtocolError{Code: "INVALID_PARAMS", Message: "bad input", Details: map[string]any{"error_kind": "field", "field": "lease_token"}}
			switch name {
			case "nil_response":
				tr.response = nil
			case "provider_error":
				tr.response = &plugin.Response{Error: pe}
			case "transport_error":
				tr.err = context.DeadlineExceeded
			}
			pm := plugin.NewPluginManager()
			pm.InsertTestPlugin("contract", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "contract"}}, Transport: tr, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
			router := plugin.NewComponentRouter(pm)
			if name == "nil_router" {
				router = nil
			}
			raw, err := newDaemonInvoke(router)(context.Background(), "worker_lease", nil)
			switch name {
			case "nil_response":
				var got *plugin.ProtocolError
				if raw != nil || !errors.As(err, &got) || got.ErrorCode() != daemonproto.CodeInternal || got.ErrorKind() != daemonproto.ErrorKindNilDaemonResponse || !strings.Contains(got.Message, "worker_lease") {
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
			case "nil_router":
				if err == nil || !strings.Contains(err.Error(), "no router configured") || tr.request != nil {
					t.Fatalf("error=%v request=%+v", err, tr.request)
				}
				return
			default:
				if err != nil || string(raw) != string(tr.response.Result) {
					t.Fatalf("result=%s error=%v", raw, err)
				}
			}
			if tr.request == nil || tr.request.Method != "worker_lease" {
				t.Fatalf("request=%+v", tr.request)
			}
		})
	}
}
