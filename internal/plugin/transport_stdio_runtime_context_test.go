package plugin

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	wire "wefthq.dev/weft/core/plugin/transport"
)

func TestStdioRuntimeContextPeer(t *testing.T) {
	args := os.Args
	if len(args) < 2 || args[len(args)-2] != "runtime-context-peer" {
		return
	}
	reader, writer := wire.NewReader(os.Stdin), wire.NewWriter(os.Stdout)
	if _, err := reader.ReadFrame(); err != nil {
		os.Exit(2)
	}
	if err := writer.WriteFrame(InitResponse{
		Type: TypeInitResponse, Name: "runtime-context-peer", ProtocolVersion: args[len(args)-1],
	}); err != nil {
		os.Exit(2)
	}
	frame, err := reader.ReadFrame()
	if err != nil {
		os.Exit(2)
	}
	var req Request
	if json.Unmarshal(frame, &req) != nil {
		os.Exit(2)
	}
	if err := writer.WriteFrame(Response{Type: TypeResponse, RequestID: req.RequestID, Result: json.RawMessage(frame)}); err != nil {
		os.Exit(2)
	}
	_, _ = reader.ReadFrame() // Wait for Shutdown before exiting.
	os.Exit(0)
}

func TestStdioRuntimeContextUsesNegotiatedEnvelope(t *testing.T) {
	legacySchema, err := os.ReadFile("../../core/plugin/transport/testdata/request-v1.0.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties           map[string]json.RawMessage
		Required             []string
		AdditionalProperties bool `json:"additionalProperties"`
	}
	if err := json.Unmarshal(legacySchema, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.AdditionalProperties || len(schema.Required) == 0 {
		t.Fatal("expected closed legacy request schema")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"1.0", wire.ProtocolVersion} {
		t.Run(version, func(t *testing.T) {
			peer := NewStdioTransportNamed(self, "runtime-context-peer", "-test.run=^TestStdioRuntimeContextPeer$", "--", "runtime-context-peer", version)
			if err := peer.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = peer.Close() })
			if _, err := Handshake(peer, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
				t.Fatal(err)
			}
			peer.StartReadLoop()
			req := &Request{
				Type: TypeRequest, Component: "example", Method: "inspect", RequestID: "runtime-test",
				Params:         json.RawMessage(`{"example":"parameter"}`),
				RuntimeContext: json.RawMessage(`{"version":1,"recipient":{"plugin_id":"example","discovery_source":"project"},"component_owners":{},"capabilities":{}}`),
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			resp, err := peer.Send(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(resp.Result, &fields); err != nil {
				t.Fatal(err)
			}
			if version == "1.0" {
				for key := range fields {
					if _, ok := schema.Properties[key]; !ok {
						t.Fatalf("legacy envelope has unknown property %s", key)
					}
				}
				for _, key := range schema.Required {
					if fields[key] == nil {
						t.Fatalf("legacy envelope missing required property %s", key)
					}
				}
			} else if _, err := wire.DecodeRuntimeContext(fields["runtime_context"]); err != nil {
				t.Fatal(err)
			}
			if string(fields["params"]) != string(req.Params) {
				t.Fatalf("method parameters changed: %s", fields["params"])
			}
		})
	}
}
