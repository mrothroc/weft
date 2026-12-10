package plugin

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	wire "wefthq.dev/weft/core/plugin/transport"
)

const privateDiagnosticCanary = "private-runtime-authority-probe"

func privateDiagnosticMarkers() []string {
	sum := sha256.Sum256([]byte(privateDiagnosticCanary))
	return []string{privateDiagnosticCanary, base64.StdEncoding.EncodeToString([]byte(privateDiagnosticCanary)), hex.EncodeToString(sum[:])}
}

func TestPrivateDiagnosticsChild(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "private-diagnostics-child" {
		return
	}
	reader, writer := wire.NewReader(os.Stdin), wire.NewWriter(os.Stdout)
	stderr := func() {
		for _, marker := range privateDiagnosticMarkers() {
			_, _ = fmt.Fprintln(os.Stderr, marker)
			_, _ = fmt.Fprintf(os.Stderr, "WEFT_INIT_PROGRESS {\"version\":1,\"sequence\":1,\"phase\":%q,\"event\":\"begin\",\"started_unix_nano\":1,\"elapsed_ns\":0}\n", marker)
		}
	}
	if os.Getenv("PRIVATE_DIAGNOSTICS_STARTUP") == "1" {
		stderr()
	}
	emitted, held := 0, ""
	progress := func(id string) {
		for _, marker := range privateDiagnosticMarkers() {
			if writer.WriteFrame(wire.Progress{Type: TypeProgress, RequestID: id, Message: marker}) != nil {
				os.Exit(2)
			}
			emitted++
		}
	}
	for {
		raw, err := reader.ReadFrame()
		if err != nil {
			os.Exit(0)
		}
		var req Request
		if json.Unmarshal(raw, &req) != nil {
			os.Exit(2)
		}
		switch req.Type {
		case TypeShutdown:
			os.Exit(0)
		case TypeInit:
			if writer.WriteFrame(InitResponse{Type: TypeInitResponse, Name: "private-fixture", ProtocolVersion: wire.ProtocolVersion}) != nil {
				os.Exit(2)
			}
			continue
		}
		if req.Method == "public" {
			if writer.WriteFrame(wire.Progress{Type: TypeProgress, RequestID: req.RequestID, Message: "benign public progress"}) != nil {
				os.Exit(2)
			}
		} else {
			progress(req.RequestID)
			stderr()
		}
		if req.Method == "hold" {
			held = req.RequestID
			continue
		}
		if req.Method == "flush" {
			progress(held)
			progress("")
			progress("unknown-request")
			stderr()
			held = ""
		}
		response := Response{Type: TypeResponse, RequestID: req.RequestID, Result: json.RawMessage(fmt.Sprintf(`{"emitted":%d}`, emitted))}
		if req.Method == "refuse" || req.Method == "malformed" {
			errorJSON := `{"code":"CONFLICT","message":"safe fixture refusal","details":{"error_kind":"fixture"}}`
			if req.Method == "malformed" {
				errorJSON = `{"code":"CONFLICT","message":"safe fixture refusal","details":{"error_kind":"unknown","error_kind":"fixture"}}`
			}
			if _, err := fmt.Fprintf(os.Stdout, "{\"type\":\"response\",\"request_id\":%q,\"error\":%s}\n", req.RequestID, errorJSON); err != nil {
				os.Exit(2)
			}
		} else if writer.WriteFrame(response) != nil {
			os.Exit(2)
		}
		// A later flush also proves processing after callback removal/cancellation.
		if req.Method != "public" {
			progress(req.RequestID)
		}
	}
}
