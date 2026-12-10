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

type characterizationInvokeTransport struct {
	response *plugin.Response
	err      error
	request  *plugin.Request
}

func (tr *characterizationInvokeTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	tr.request = req
	return tr.response, tr.err
}
func (*characterizationInvokeTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (*characterizationInvokeTransport) Close() error { return nil }

func TestDaemonprotoCharacterization_NewDaemonInvoke(t *testing.T) {
	for _, name := range []string{"nil_response_error", "success_bytes", "typed_error_preserved", "transport_error", "nil_router"} {
		t.Run(name, func(t *testing.T) {
			tr := &characterizationInvokeTransport{response: &plugin.Response{Result: json.RawMessage(` { "opaque": true } `)}}
			pe := &plugin.ProtocolError{Code: "INVALID_PARAMS", Message: "bad input", Details: map[string]any{"error_kind": "field", "field": "lease_token"}}
			switch name {
			case "nil_response_error":
				tr.response = nil
			case "typed_error_preserved":
				tr.response = &plugin.Response{Error: pe}
			case "transport_error":
				tr.err = context.DeadlineExceeded
			}
			pm := plugin.NewPluginManager()
			pm.InsertTestPlugin("characterization", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "characterization"}}, Transport: tr, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
			router := plugin.NewComponentRouter(pm)
			if name == "nil_router" {
				router = nil
			}
			invoke := newDaemonInvoke(router)

			result, err := invoke(context.Background(), "worker_lease", nil)
			switch name {
			case "nil_response_error":
				var got *plugin.ProtocolError
				if !errors.As(err, &got) || got.Code != daemonproto.CodeInternal || got.ErrorKind() != daemonproto.ErrorKindNilDaemonResponse || !strings.Contains(got.Message, "worker_lease") {
					t.Fatalf("error=%v", err)
				}
			case "success_bytes":
				if err != nil || string(result) != string(tr.response.Result) {
					t.Fatalf("result=%s error=%v", result, err)
				}
			case "typed_error_preserved":
				var got *plugin.ProtocolError
				if !errors.As(err, &got) || got != pe || got.Details["field"] != "lease_token" {
					t.Fatalf("error=%v typed=%+v", err, got)
				}
			case "transport_error":
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("error=%v", err)
				}
			case "nil_router":
				if err == nil || !strings.Contains(err.Error(), "no router configured") {
					t.Fatalf("error=%v", err)
				}
				if tr.request != nil {
					t.Fatal("nil router sent request")
				}
				return
			}
			if tr.request == nil || tr.request.Method != "worker_lease" || tr.request.Component != "daemon" {
				t.Fatalf("request=%+v", tr.request)
			}
		})
	}
}
