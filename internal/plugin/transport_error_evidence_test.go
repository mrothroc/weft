package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	wire "wefthq.dev/weft/core/plugin/transport"
)

func TestErrorEvidenceChild(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "error-evidence-child" {
		return
	}
	reader, writer := wire.NewReader(os.Stdin), wire.NewWriter(os.Stdout)
	if _, err := reader.ReadFrame(); err != nil {
		os.Exit(2)
	}
	if writer.WriteFrame(InitResponse{Type: TypeInitResponse, Name: "evidence-fixture", Version: "1.0.0", ProtocolVersion: wire.ProtocolVersion}) != nil {
		os.Exit(2)
	}
	for {
		raw, err := reader.ReadFrame()
		if err != nil {
			os.Exit(0)
		}
		var request Request
		if json.Unmarshal(raw, &request) != nil {
			os.Exit(2)
		}
		if request.Type == TypeShutdown {
			os.Exit(0)
		}
		details := `{"error_kind":"refused","binding":{"run_id":"run-a"}}`
		switch request.Method {
		case "duplicate-kind":
			details = `{"error_kind":"unknown","error_kind":"refused","binding":{"run_id":"run-a"}}`
		case "reverse-kind":
			details = `{"error_kind":"refused","error_kind":"unknown","binding":{"run_id":"run-a"}}`
		case "nested-alias":
			details = `{"error_kind":"refused","binding":{"run_id":"unknown","RUN_ID":"run-a"}}`
		case "escaped-duplicate":
			details = `{"error_kind":"refused","binding":{"run_id":"unknown","run\u005fid":"run-a"}}`
		case "invalid-utf8":
			details = "{\"error_kind\":\"refused\",\"binding\":\"" + string([]byte{0xff}) + "\"}"
		case "rounded-number":
			details = `{"error_kind":"refused","count":9007199254740993}`
		case "redacted-authority":
			details = `{"error_kind":"refused","binding":"evidence-secret-marker"}`
		}
		if strings.HasPrefix(request.Method, "scheduler-fenced") {
			details = `{"error_kind":"dispatch_lifecycle_fenced","provider_namespace":"provider","task_id":"task","acquisition_id":"attempt-A","generation":"1","reason":"replaced"}`
			switch request.Method {
			case "scheduler-fenced-duplicate":
				details = strings.Replace(details, `"generation":"1"`, `"generation":"1","generation":"1"`, 1)
			case "scheduler-fenced-mismatch":
				details = strings.Replace(details, `"acquisition_id":"attempt-A"`, `"acquisition_id":"attempt-B"`, 1)
			}
		}
		errJSON := `{"code":"CONFLICT","message":"evidence-secret-marker","details":` + details + `}`
		if request.Method == "duplicate-code" {
			errJSON = `{"code":"CONFLICT","code":"INVALID_PARAMS","message":"m","details":` + details + `}`
		}
		if request.Method == "unknown-error-field" {
			errJSON = strings.TrimSuffix(errJSON, "}") + `,"extra":true}`
		}
		suffix := ""
		if request.Method == "duplicate-error" {
			suffix = `,"error":` + errJSON
		}
		if request.Method == "result-and-error" {
			suffix = `,"result":{}`
		}
		if _, err := fmt.Fprintf(os.Stdout, "{\"type\":\"response\",\"request_id\":%q,\"error\":%s%s}\n", request.RequestID, errJSON, suffix); err != nil {
			os.Exit(2)
		}
	}
}

func TestStdioOriginalErrorEvidence(t *testing.T) {
	transport := newErrorEvidenceTransport(t)
	for _, method := range []string{"valid", "duplicate-kind", "reverse-kind", "duplicate-error", "duplicate-code", "nested-alias", "escaped-duplicate", "invalid-utf8", "unknown-error-field", "result-and-error", "rounded-number", "redacted-authority"} {
		t.Run(method, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err := transport.Send(ctx, &Request{Type: TypeRequest, Component: "fixture", Method: method, RequestID: method})
			var protocol *ProtocolError
			if !errors.As(err, &protocol) {
				t.Fatal("fixture failed to deliver its error response")
			}
			if got, want := protocol.HasValidatedErrorEvidence(), method == "valid"; got != want {
				t.Fatalf("original authority evidence = %t, want %t", got, want)
			}
			if strings.Contains(protocol.Message, "evidence-secret-marker") {
				t.Fatal("diagnostic secret escaped sanitation")
			}
			if method == "valid" {
				copy := sanitizeProtocolError(nil, protocol)
				if !copy.HasValidatedErrorEvidence() {
					t.Fatal("second safe ingress copy dropped evidence")
				}
				copy.Details["error_kind"] = "changed"
				if copy.HasValidatedErrorEvidence() {
					t.Fatal("mutated authority retained evidence")
				}
			}
		})
	}
}

func newErrorEvidenceTransport(t *testing.T) *StdioTransport {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_HOME", home)
	t.Setenv("WEFT_TASK_TOKEN", "evidence-secret-marker")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	transport := NewStdioTransportNamed(self, "evidence", "-test.run=^TestErrorEvidenceChild$", "--", "error-evidence-child")
	transport.SetEnv("HOME", home)
	transport.SetEnv("WEFT_HOME", home)
	if err := transport.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transport.Close() })
	if _, err := Handshake(transport, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	transport.StartReadLoop()
	return transport
}
func TestSchedulerFencing_StdioErrorEvidence(t *testing.T) {
	tr := newErrorEvidenceTransport(t)
	a := daemonproto.SchedulerAcquisition{AcquisitionID: "attempt-A", TaskID: "task", RepoRoot: "/project", ProviderNamespace: "provider", Lease: daemonproto.SchedulerLeaseRef{Token: "evidence-secret-marker", Generation: "1"}}
	for _, method := range []string{"scheduler-fenced", "scheduler-fenced-duplicate", "scheduler-fenced-mismatch"} {
		t.Run(method, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(WithPrivateDiagnostics(t.Context()), 5*time.Second)
			defer cancel()
			_, err := tr.Send(ctx, &Request{Type: TypeRequest, Component: "fixture", Method: method, RequestID: method})
			if err == nil {
				t.Fatal("missing real stdio refusal")
			}
			classified := daemonproto.DecodeSchedulerAcquisitionFencingError(err, a)
			var fenced *daemonproto.SchedulerAcquisitionFencedError
			if errors.As(classified, &fenced) != (method == "scheduler-fenced") {
				t.Fatal("raw stdio fencing evidence misclassified", classified)
			}
			if method == "scheduler-fenced" && !errors.Is(classified, executor.ErrLeaseLost) {
				t.Fatal("real provider refusal lost typed lease loss")
			}
			if strings.Contains(fmt.Sprintf("%+v", classified), a.Lease.Token) {
				t.Fatal("private provider bearer/diagnostic escaped safe ingress")
			}
		})
	}
}
