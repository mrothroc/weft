package pluginruntime

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

type protocolFakeTransport struct {
	t       *testing.T
	handler func(*plugin.Request) (json.RawMessage, *plugin.ProtocolError, error)
	seen    []plugin.Request
}

func (f *protocolFakeTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	if req == nil {
		f.t.Fatal("nil request")
	}
	copied := *req
	copied.Params = append(json.RawMessage(nil), req.Params...)
	f.seen = append(f.seen, copied)

	result, protocolErr, err := f.handler(req)
	if err != nil {
		return nil, err
	}
	return &plugin.Response{
		Type:      plugin.TypeResponse,
		RequestID: req.RequestID,
		Result:    result,
		Error:     protocolErr,
	}, nil
}

func (f *protocolFakeTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (f *protocolFakeTransport) Close() error { return nil }

func newProtocolTestRouter(t *testing.T, component string, handler func(*plugin.Request) (json.RawMessage, *plugin.ProtocolError, error)) (*plugin.ComponentRouter, *protocolFakeTransport) {
	t.Helper()

	transport := &protocolFakeTransport{t: t, handler: handler}
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin(component+"-plugin", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{
			Manifest: &plugin.Manifest{Name: component + "-plugin"},
			Source:   plugin.SourceProject,
		},
		Transport:   transport,
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{component: true},
	})
	return plugin.NewComponentRouter(pm), transport
}

func marshalTestResult(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	return raw
}

func decodeTestParams(t *testing.T, req plugin.Request, out any) {
	t.Helper()
	if err := json.Unmarshal(req.Params, out); err != nil {
		t.Fatalf("decode params for %s: %v", req.Method, err)
	}
}
