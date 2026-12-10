package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
	wire "wefthq.dev/weft/core/plugin/transport"
)

// A real plugin process returns the reference as both a literal control and an
// overlapping diagnostic. No replacement algorithm is duplicated in the test.
func TestLiveOverlapPluginChild(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "live-overlap-child" {
		return
	}
	reader, writer := wire.NewReader(os.Stdin), wire.NewWriter(os.Stdout)
	if _, err := reader.ReadFrame(); err != nil {
		os.Exit(2)
	}
	if err := writer.WriteFrame(InitResponse{Type: TypeInitResponse, Name: "live-overlap", Version: "1.0.0", ProtocolVersion: wire.ProtocolVersion, Components: []string{"tools"}}); err != nil {
		os.Exit(2)
	}
	for {
		frame, err := reader.ReadFrame()
		if err == io.EOF {
			os.Exit(0)
		}
		if err != nil {
			os.Exit(2)
		}
		var req Request
		if json.Unmarshal(frame, &req) != nil {
			os.Exit(2)
		}
		if req.Type == TypeShutdown {
			os.Exit(0)
		}
		var params struct {
			LeaseRootContext coreplugin.LeaseRootContext `json:"lease_root_context"`
		}
		if json.Unmarshal(req.Params, &params) != nil {
			os.Exit(2)
		}
		reference := params.LeaseRootContext.Reference
		text := reference
		if req.Method == "overlap" {
			text = "env" + reference
		}
		resp := &Response{Type: TypeResponse, RequestID: req.RequestID, Error: &ProtocolError{Code: "NOT_FOUND", Message: "LIVE_CONTROL " + text, Details: map[string]any{"echo": text}}}
		if writer.WriteFrame(resp) != nil {
			os.Exit(2)
		}
	}
}

func TestLiveStdioCrossInventoryOverlapRedactsAllFragments(t *testing.T) {
	reference, err := coreplugin.LeaseRootRandom()
	if err != nil {
		t.Fatal(err)
	}
	secret := "env" + reference[:20]
	t.Setenv("WEFT_API_TOKEN", secret)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	transport := NewStdioTransportNamed(self, "live-overlap", "-test.run=^TestLiveOverlapPluginChild$", "--", "live-overlap-child")
	if err := transport.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transport.Close() }()
	if _, err := Handshake(transport, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	transport.StartReadLoop()
	params, err := json.Marshal(map[string]any{"lease_root_context": coreplugin.LeaseRootContext{Reference: reference}})
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"literal_control", "overlap"} {
		t.Run(method, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			_, err := transport.Send(ctx, &Request{Type: TypeRequest, Component: "tools", Method: method, Params: params})
			var pe *ProtocolError
			if !errors.As(err, &pe) || pe.Code != "NOT_FOUND" {
				t.Fatalf("missing provider error: %v", err)
			}
			raw, err := json.Marshal(pe)
			if err != nil {
				t.Fatal(err)
			}
			diagnostic := string(raw)
			if !strings.Contains(diagnostic, "LIVE_CONTROL") || !strings.Contains(diagnostic, "[REDACTED]") {
				t.Fatalf("diagnostic controls missing: %s", diagnostic)
			}
			for _, fragment := range []string{reference[:20], reference[20:], secret} {
				if strings.Contains(diagnostic, fragment) {
					t.Errorf("secret/reference fragment %q survived real Send ingress: %s", fragment, diagnostic)
				}
			}
		})
	}
}
