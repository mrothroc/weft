package conformancetest

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

//go:embed testdata/resolve_pool_options.json
var poolOptionsWire []byte

// RunResolvePoolOptionsWire checks both directions of the optional exchange.
func RunResolvePoolOptionsWire(t *testing.T) {
	t.Helper()
	var frames []json.RawMessage
	if err := jsonstrict.Decode(poolOptionsWire, &frames); err != nil || len(frames) != 3 {
		t.Fatal("expected three pool options frames")
	}
	check := func(i int, frame, dest any) []byte {
		t.Helper()
		var buf bytes.Buffer
		if err := transport.NewWriter(&buf).WriteFrame(frame); err != nil {
			t.Fatal(err)
		}
		if buf.String() != string(frames[i])+"\n" {
			t.Fatalf("pool options frame %d changed: %s", i, buf.String())
		}
		raw, err := transport.NewReader(&buf, transport.WithRequiredTerminator()).ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		if err := jsonstrict.Decode(raw, dest); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	marshal := func(v any) json.RawMessage {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	params := daemonproto.ResolvePoolOptionsParams{Version: daemonproto.ResolvePoolOptionsVersion, Mode: daemonproto.DispatchModePoll, ProviderOptions: map[string]string{"a": "x"}}
	var req transport.Request
	check(0, transport.Request{Type: transport.TypeRequest, Component: "daemon", Method: daemonproto.MethodResolvePoolOptions, Params: marshal(params), RequestID: "r1"}, &req)
	p, err := daemonproto.DecodeResolvePoolOptionsParams(req.Params)
	if err != nil || !reflect.DeepEqual(p, params) {
		t.Fatal("pool options request changed")
	}
	result := daemonproto.ResolvePoolOptionsResult{Version: daemonproto.ResolvePoolOptionsVersion, ProviderOptions: map[string]string{"a": "x", "b": "y"}}
	var reply transport.Response
	check(1, transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Result: marshal(result)}, &reply)
	r, err := daemonproto.DecodeResolvePoolOptionsResult(reply.Result, p)
	if err != nil || !reflect.DeepEqual(r, result) {
		t.Fatal("pool options result changed")
	}
	pe, err := daemonproto.EncodeResolvePoolOptionsRefusal(daemonproto.PoolOptionsMissing)
	if err != nil {
		t.Fatal(err)
	}
	var refused transport.Response
	raw := check(2, transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Error: pe}, &refused)
	refused.Error.CaptureResponseErrorWire(raw, req.RequestID)
	refused.Error.CopyValidatedErrorEvidence(pe, func(b []byte, id string) bool {
		var resp transport.Response
		return jsonstrict.Decode(b, &resp) == nil && resp.Type == transport.TypeResponse && resp.RequestID == id && resp.Error != nil && resp.Result == nil
	})
	details, err := daemonproto.DecodeResolvePoolOptionsRefusal(pe)
	if err != nil || details.ErrorKind != "provider_options_invalid" || details.Reason != "missing" {
		t.Fatal("pool options refusal changed")
	}
}
