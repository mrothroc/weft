package mcp

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"encoding/json"
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin"
)

type identityTransport struct {
	send func(context.Context) (*plugin.Response, error)
}

func (f identityTransport) Send(ctx context.Context, _ *plugin.Request) (*plugin.Response, error) {
	return f.send(ctx)
}
func (identityTransport) Listen(context.Context) <-chan plugin.Message {
	c := make(chan plugin.Message)
	close(c)
	return c
}
func (identityTransport) Close() error { return nil }

func identityProxy(tr plugin.Transport) *PluginProxyTool {
	p := NewPluginProxyTool("probe", "Probe", nil, tr, "tools", time.Millisecond, WithServingIdentity(plugin.ServingPluginIdentity{ID: "weft-local", Origin: "bundled", Version: "0.1.0"}))
	return p
}
func assertResultIdentity(t *testing.T, r *gomcp.CallToolResult, message string) {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if err = json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	_ = json.Unmarshal(wire.Meta["serving_plugin"], &got)
	if !reflect.DeepEqual(got, map[string]string{"id": "weft-local", "origin": "bundled", "version": "0.1.0"}) {
		t.Fatalf("%s: %s", message, raw)
	}
}
func TestPluginProxyToolServingIdentity(t *testing.T) {
	for _, failure := range []bool{false, true} {
		name := "success"
		if failure {
			name = "plugin_error"
		}
		t.Run(name, func(t *testing.T) {
			tr := identityTransport{func(context.Context) (*plugin.Response, error) {
				r := &plugin.Response{Result: json.RawMessage(`{"ok":true}`)}
				if failure {
					r.Error = &plugin.ProtocolError{Code: "REFUSED", Message: "plugin refusal"}
				}
				return r, nil
			}}
			r, e := identityProxy(tr).Handle(context.Background(), gomcp.CallToolRequest{})
			if e != nil {
				t.Fatal(e)
			}
			if r.IsError != failure {
				t.Fatal("incorrect error flag")
			}
			assertResultIdentity(t, r, "missing serving plugin identity in result _meta")
		})
	}
}

func TestPluginProxyToolStructuralReviewPassthrough(t *testing.T) {
	payload := `{"disposition":"APPROVED","review_scope":"structural","checks_run":["file-integrity"],"content_evaluated":false}`
	transport := identityTransport{func(context.Context) (*plugin.Response, error) {
		return &plugin.Response{Result: json.RawMessage(payload)}, nil
	}}
	result, err := identityProxy(transport).Handle(t.Context(), gomcp.CallToolRequest{})
	if err != nil || result.IsError || len(result.Content) != 1 {
		t.Fatalf("unexpected tool result: %v, %v", result, err)
	}
	if content, ok := result.Content[0].(gomcp.TextContent); !ok || content.Text != payload {
		t.Errorf("MCP changed the structural result: %v", result.Content)
	}
	assertResultIdentity(t, result, "missing serving plugin identity in structural result")
}
func TestPluginProxyToolHostErrorServingIdentity(t *testing.T) {
	for _, name := range []string{"timeout", "transport_unavailable", "transport_protocol_error"} {
		t.Run(name, func(t *testing.T) {
			tr := identityTransport{func(ctx context.Context) (*plugin.Response, error) {
				switch name {
				case "timeout":
					<-ctx.Done()
					return nil, ctx.Err()
				case "transport_protocol_error":
					return nil, &plugin.ProtocolError{Code: "OFFLINE", Message: "offline"}
				default:
					return nil, errors.New("offline")
				}
			}}
			r, e := identityProxy(tr).Handle(context.Background(), gomcp.CallToolRequest{})
			if e != nil {
				t.Fatal(e)
			}
			if !r.IsError {
				t.Fatal("expected host error")
			}
			var envelope struct {
				Code string `json:"code"`
			}
			if e = json.Unmarshal([]byte(r.Content[0].(gomcp.TextContent).Text), &envelope); e != nil {
				t.Fatal(e)
			}
			want := map[string]string{"timeout": "TIMEOUT", "transport_unavailable": "PROVIDER_UNAVAILABLE", "transport_protocol_error": "OFFLINE"}[name]
			if envelope.Code != want {
				t.Fatalf("code=%s want %s", envelope.Code, want)
			}
			assertResultIdentity(t, r, "host error missing routed plugin identity in result _meta")
		})
	}
}
func TestPluginProxyToolStampPreservesContent(t *testing.T) {
	for _, raw := range []string{`{"message":"λ\n", "number":9007199254740993}`, `[]`, `"text"`, `{"_weft_cli":{"stdout":"first","stderr":"second"}}`, ``} {
		t.Run(raw, func(t *testing.T) {
			tr := identityTransport{func(context.Context) (*plugin.Response, error) {
				return &plugin.Response{Result: json.RawMessage(raw)}, nil
			}}
			plain := NewPluginProxyTool("probe", "Probe", nil, tr, "tools", time.Second)
			a, _ := plain.Handle(context.Background(), gomcp.CallToolRequest{})
			b, _ := identityProxy(tr).Handle(context.Background(), gomcp.CallToolRequest{})
			if !reflect.DeepEqual(a.Content, b.Content) {
				t.Fatal("plugin content changed")
			}
			assertResultIdentity(t, b, "missing serving plugin identity in result _meta")
		})
	}
}

func TestPluginProxyToolUnavailableResponses(t *testing.T) {
	for _, name := range []string{"nil_transport", "empty_response", "encoding"} {
		t.Run(name, func(t *testing.T) {
			var tr plugin.Transport
			if name != "nil_transport" {
				tr = identityTransport{func(context.Context) (*plugin.Response, error) { return nil, nil }}
			}
			req := gomcp.CallToolRequest{}
			if name == "encoding" {
				req.Params.Arguments = map[string]any{"value": make(chan int)}
			}
			result, err := identityProxy(tr).Handle(context.Background(), req)
			if err != nil || !result.IsError {
				t.Fatalf("result=%v error=%v", result, err)
			}
			assertResultIdentity(t, result, "host error missing routed plugin identity in result _meta")
		})
	}
}
func TestPluginResultIdentitySurvivesDecorators(t *testing.T) {
	for _, refusal := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh", true: "refusal"}[refusal], func(t *testing.T) {
			calls := 0
			tr := identityTransport{func(context.Context) (*plugin.Response, error) {
				calls++
				return &plugin.Response{Result: json.RawMessage(`{"ok":true}`)}, nil
			}}
			proxy := identityProxy(tr)
			var watcher *staleBinaryWatcher
			if refusal {
				enableStalenessGuard(t)
				watcher = newStaleBinaryWatcherForPath("/nonexistent/identity-probe")
			} else {
				t.Setenv(EnvDisableStalenessCheck, "1")
				watcher = newStaleBinaryWatcherWithDeps(fixtureDeps(writeFakeBinary(t, "identity")))
			}
			result, err := composeToolHandlerDecorators(proxy, nil, nil, watcher, capability.New())(context.Background(), gomcp.CallToolRequest{})
			if err != nil {
				t.Fatal(err)
			}
			assertResultIdentity(t, result, "missing serving plugin identity in result _meta")
			if refusal && calls != 0 {
				t.Fatal("refusal reached transport")
			}
			raw, _ := json.Marshal(result.Content)
			if !strings.Contains(string(raw), "daemon_freshness") {
				t.Fatal("freshness disappeared")
			}
		})
	}
}
func TestServingIdentityStampCopiesMetadata(t *testing.T) {
	original := gomcp.NewToolResultText("unchanged")
	original.Meta = map[string]any{"other": true}
	stamped := stampServingPluginIdentity(original, plugin.ServingPluginIdentity{ID: "first"})
	if original.Meta["serving_plugin"] != nil || stamped.Meta["other"] != true {
		t.Fatal("metadata ownership changed")
	}
	stamped.Meta["other"] = false
	if original.Meta["other"] != true {
		t.Fatal("map alias")
	}
	second := stampServingPluginIdentity(stamped, plugin.ServingPluginIdentity{ID: "second"})
	if stamped.Meta["serving_plugin"].(plugin.ServingPluginIdentity).ID != "first" || second.Meta["serving_plugin"].(plugin.ServingPluginIdentity).ID != "second" {
		t.Fatal("stamp not independent")
	}
}

func TestPluginProxyToolErrorContentPreserved(t *testing.T) {
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "protocol", true: "control"}[control], func(t *testing.T) {
			tr := identityTransport{func(context.Context) (*plugin.Response, error) {
				if control {
					return &plugin.Response{Result: json.RawMessage(`{"_weft_cli":{"stdout":"λ\n","stderr":"details","exit_code":2,"error":"refused"}}`)}, nil
				}
				return &plugin.Response{Error: &plugin.ProtocolError{Code: "REFUSED", Message: "λ\n", Details: map[string]any{"value": "unchanged"}}}, nil
			}}
			plain := NewPluginProxyTool("probe", "Probe", nil, tr, "tools", time.Second)
			a, _ := plain.Handle(context.Background(), gomcp.CallToolRequest{})
			b, _ := identityProxy(tr).Handle(context.Background(), gomcp.CallToolRequest{})
			if !reflect.DeepEqual(a.Content, b.Content) || a.IsError != b.IsError {
				t.Fatal("error content changed")
			}
			assertResultIdentity(t, b, "missing serving plugin identity in result _meta")
		})
	}
}

func TestPluginResultIdentityOnCapabilityRefusal(t *testing.T) {
	installCapabilityGatingManifestForTest(t, map[string]CapGateEntry{"probe.locked": {RequiredCapability: "probe:admin"}})
	t.Setenv(EnvDisableStalenessCheck, "1")
	watcher := newStaleBinaryWatcherWithDeps(fixtureDeps(writeFakeBinary(t, "identity")))
	proxy := identityProxy(identityTransport{func(context.Context) (*plugin.Response, error) {
		t.Fatal("refused call reached transport")
		return nil, nil
	}})
	result, err := composeToolHandlerDecorators(proxy, nil, nil, watcher, capability.New())(context.Background(), callToolRequest("probe", "locked"))
	if err != nil || !result.IsError {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertResultIdentity(t, result, "missing serving plugin identity in result _meta")
	host := staticTextTool{name: "host", text: `{"ok":true}`}
	unserved, err := composeToolHandlerDecorators(host, nil, nil, watcher, capability.New())(context.Background(), gomcp.CallToolRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if unserved.Meta["serving_plugin"] != nil {
		t.Fatal("fabricated host identity")
	}
}
