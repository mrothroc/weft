package pluginserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func TestServerRuntimeContextRawAdmission(t *testing.T) {
	const valid = `{"version":1,"recipient":{"plugin_id":"example","discovery_source":"bundled"},"component_owners":{},"capabilities":{}}`
	const invalid = `{"version":2}`
	const exact = `"runtime_context":`
	for _, tc := range []struct {
		name, host, members string
		wantCalls           int32
	}{
		{"exact", "1.1", exact + valid, 1},
		{"escaped exact", "1.1", `"runtime\u005fcontext":` + valid, 1},
		{"unnegotiated", "1.0", exact + valid, 0},
		{"invalid", "1.1", exact + invalid, 0},
		{"duplicate valid then invalid", "1.1", exact + valid + "," + exact + invalid, 0},
		{"duplicate invalid then valid", "1.1", exact + invalid + "," + exact + valid, 0},
		{"duplicate both valid", "1.1", exact + valid + "," + exact + valid, 0},
		{"escaped duplicate valid then invalid", "1.1", exact + valid + `,"runtime\u005fcontext":` + invalid, 0},
		{"escaped duplicate invalid then valid", "1.1", exact + invalid + `,"runtime\u005fcontext":` + valid, 0},
		{"alias valid then invalid", "1.1", exact + valid + `,"Runtime_Context":` + invalid, 0},
		{"alias invalid then valid", "1.1", exact + invalid + `,"Runtime_Context":` + valid, 0},
		{"alias alone", "1.1", `"Runtime_Context":` + valid, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			registry := pluginserver.NewRegistry()
			registry.Register("example", "check", func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
				calls.Add(1)
				_, err := transport.RuntimeContextFromContext(ctx)
				return json.RawMessage(`{}`), err
			})
			var input, output bytes.Buffer
			writer := transport.NewWriter(&input)
			if err := writer.WriteFrame(transport.InitMessage{Type: transport.TypeInit, ProtocolVersion: tc.host}); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&input, `{"type":"request","component":"example","method":"check","request_id":"check","params":{"runtime_context":null},%s}`+"\n", tc.members)
			if err := pluginserver.NewServer("example", "1", nil, registry).Serve(t.Context(), &input, &output); err != nil {
				t.Fatal(err)
			}
			reader := transport.NewReader(&output)
			if _, err := reader.ReadFrame(); err != nil {
				t.Fatal(err)
			}
			frame, err := reader.ReadFrame()
			if err != nil {
				t.Fatal(err)
			}
			var response transport.Response
			if err := json.Unmarshal(frame, &response); err != nil {
				t.Fatal(err)
			}
			if got := calls.Load(); got != tc.wantCalls {
				t.Fatalf("handler calls = %d, want %d", got, tc.wantCalls)
			}
			if tc.wantCalls == 0 && (response.Error == nil || response.Error.Code != transport.ProtocolCodeInvalidRequest) {
				t.Fatalf("expected invalid request, got %s", frame)
			}
			if tc.wantCalls != 0 && response.Error != nil {
				t.Fatalf("valid request refused: %s", frame)
			}
		})
	}
}
