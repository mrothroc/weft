package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
	wire "wefthq.dev/weft/core/plugin/transport"
)

const boundaryCanary = "synthetic-boundary-canary-123"

var boundaryMethods = [][2]string{{"meta", "workflow"}, {"storage", StorageMethodPing}, {"tools", "handle"}, {"storage", coreplugin.ExecutionCredentialMethod}}

func boundaryError() *ProtocolError {
	return &ProtocolError{Code: "NOT_FOUND", Message: "echo " + boundaryCanary, Details: map[string]any{"nested": []any{boundaryCanary, map[string]any{boundaryCanary: boundaryCanary}}, "error_kind": "fixture_refusal"}}
}
func boundaryReply(method string) *Response {
	if method == "numeric-error" {
		return &Response{Type: TypeResponse, Error: &ProtocolError{Code: "FORBIDDEN", Message: "numeric diagnostic", Details: numericDiagnosticDetails()}}
	}
	if method == "numeric-success" {
		return &Response{Type: TypeResponse, Result: json.RawMessage(`{"requested":12345678}`)}
	}
	if method == "success" {
		return &Response{Type: TypeResponse, Result: json.RawMessage(`{"requested":"` + boundaryCanary + `"}`)}
	}
	if method == "control" {
		return &Response{Type: TypeResponse, Error: &ProtocolError{Code: "NOT_FOUND", Message: "plain control", Details: map[string]any{"count": float64(42)}}}
	}
	return &Response{Type: TypeResponse, Error: boundaryError()}
}
func assertBoundaryError(t *testing.T, resp *Response, err error) {
	t.Helper()
	var pe *ProtocolError
	if err == nil && resp != nil {
		err = resp.Error
	}
	if !errors.As(err, &pe) {
		t.Fatalf("missing typed error: %v", err)
	}
	data, _ := json.Marshal(pe)
	if strings.Contains(string(data)+err.Error(), boundaryCanary) {
		t.Fatal("known inherited value escaped transport ingress")
	}
	if pe.Code != "NOT_FOUND" || pe.ErrorKind() != "fixture_refusal" {
		t.Fatal("error semantics changed")
	}
}
func boundaryControlAndData(t *testing.T, send func(*Request) (*Response, error)) {
	t.Helper()
	resp, err := send(&Request{Component: "tools", Method: "control", RequestID: "control"})
	if err == nil && resp != nil {
		err = resp.Error
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != "NOT_FOUND" || pe.Message != "plain control" {
		t.Fatal("nonsecret error changed")
	}
	if !reflect.DeepEqual(pe.Details, map[string]any{"count": float64(42)}) {
		t.Fatal("nonsecret decoded details changed type or value")
	}
	details, _ := json.Marshal(pe.Details)
	if string(details) != `{"count":42}` {
		t.Fatal("nonsecret details changed")
	}
	resp, err = send(&Request{Component: "tools", Method: "success", RequestID: "success"})
	if err != nil || resp == nil || string(resp.Result) != `{"requested":"`+boundaryCanary+`"}` {
		t.Fatal("successful requested data was rewritten")
	}
}

func TestTransportSecretBoundaryChild(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "boundary-child" {
		return
	}
	reader, writer := wire.NewReader(os.Stdin), wire.NewWriter(os.Stdout)
	if _, err := reader.ReadFrame(); err != nil {
		os.Exit(2)
	}
	if err := writer.WriteFrame(InitResponse{Type: TypeInitResponse, Name: "boundary-fixture", Version: "1.0.0", ProtocolVersion: wire.ProtocolVersion, Components: []string{"tools", "meta", "storage"}}); err != nil {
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
		if req.Method != "control" && req.Method != "success" && req.Method != "lease-reference" {
			if writer.WriteFrame(Progress{Type: TypeProgress, RequestID: req.RequestID, Message: boundaryCanary}) != nil {
				os.Exit(2)
			}
		}
		resp := boundaryReply(req.Method)
		if req.Method == "lease-reference" {
			var params struct {
				LeaseRootContext coreplugin.LeaseRootContext `json:"lease_root_context"`
			}
			if json.Unmarshal(req.Params, &params) != nil {
				os.Exit(2)
			}
			resp = &Response{Type: TypeResponse, Error: &ProtocolError{
				Code: "NOT_FOUND", Message: "echo " + params.LeaseRootContext.Reference + " " + boundaryCanary,
				Details: map[string]any{"reference": params.LeaseRootContext.Reference, "credential": boundaryCanary, "error_kind": "fixture_refusal"},
			}}
		}
		resp.RequestID = req.RequestID
		if writer.WriteFrame(resp) != nil {
			os.Exit(2)
		}
	}
}

func TestTransportLeaseRootReferenceRedaction(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(coreplugin.TaskTokenEnvKey, boundaryCanary)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"Send", "RecoverableTransport"} {
		t.Run(path, func(t *testing.T) {
			args := []string{"-test.run=^TestTransportSecretBoundaryChild$", "--", "boundary-child"}
			var sender Transport
			var underlying *StdioTransport
			if path == "Send" {
				underlying = NewStdioTransportNamed(self, "lease-reference", args...)
				sender = underlying
				if err := underlying.Start(); err != nil {
					t.Fatal(err)
				}
			} else {
				recoverable := NewRecoverableTransport(self, DefaultRecoveryConfig(), args...)
				sender = recoverable
				if err := recoverable.StartForHandshake(); err != nil {
					t.Fatal(err)
				}
				underlying = recoverable.CurrentTransport()
			}
			t.Cleanup(func() { _ = sender.Close() })
			if _, err := Handshake(underlying, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
				t.Fatal(err)
			}
			underlying.StartReadLoop()
			reference, err := coreplugin.LeaseRootRandom()
			if err != nil {
				t.Fatal(err)
			}
			params, err := json.Marshal(map[string]any{"lease_root_context": coreplugin.LeaseRootContext{Reference: reference}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = sender.Send(t.Context(), &Request{Type: TypeRequest, Component: "tools", Method: "lease-reference", Params: params})
			var pe *ProtocolError
			if !errors.As(err, &pe) || pe.Code != "NOT_FOUND" || pe.ErrorKind() != "fixture_refusal" {
				t.Fatalf("provider error semantics changed: %v", err)
			}
			diagnostic, err := json.Marshal(pe)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(diagnostic), reference) {
				t.Fatal("provider echoed raw lease-root reference through " + path)
			}
			if strings.Contains(string(diagnostic), boundaryCanary) || !strings.Contains(string(diagnostic), secretRedactionMarker) {
				t.Fatal("general secret redaction was lost")
			}
		})
	}
}

func TestTransportSecretBoundaryStdio(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(coreplugin.TaskTokenEnvKey, boundaryCanary)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	transport := NewStdioTransportNamed(self, "boundary", "-test.run=^TestTransportSecretBoundaryChild$", "--", "boundary-child")
	transport.SetEnv(coreplugin.TaskTokenEnvKey, boundaryCanary)
	if err := transport.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transport.Close() }()
	if _, err := Handshake(transport, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	transport.StartReadLoop()
	for _, method := range boundaryMethods {
		var progress string
		ctx := WithProgress(context.Background(), func(s string) { progress += s })
		resp, err := transport.Send(ctx, &Request{Component: method[0], Method: method[1], RequestID: method[0] + method[1]})
		assertBoundaryError(t, resp, err)
		if progress == "" || strings.Contains(progress, boundaryCanary) {
			t.Fatal("progress diagnostic not redacted")
		}
	}
	boundaryControlAndData(t, func(req *Request) (*Response, error) { return transport.Send(context.Background(), req) })
}

func TestTransportSecretBoundaryEmbedded(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(coreplugin.TaskTokenEnvKey, boundaryCanary)
	transport := NewEmbeddedTransport()
	defer func() { _ = transport.Close() }()
	methods := append(append([][2]string{}, boundaryMethods...), [2]string{"tools", "success"}, [2]string{"tools", "control"})
	for _, method := range methods {
		method := method
		if err := transport.RegisterHandler(method[0], method[1], func(context.Context, json.RawMessage) (json.RawMessage, error) {
			resp := boundaryReply(method[1])
			if resp.Error != nil {
				return nil, resp.Error
			}
			return resp.Result, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, method := range boundaryMethods {
		resp, err := transport.Send(context.Background(), &Request{Component: method[0], Method: method[1]})
		assertBoundaryError(t, resp, err)
	}
	boundaryControlAndData(t, func(req *Request) (*Response, error) { return transport.Send(context.Background(), req) })
	if err := transport.RegisterHandler("tools", "panic", func(context.Context, json.RawMessage) (json.RawMessage, error) { panic(boundaryCanary) }); err != nil {
		t.Fatal(err)
	}
	_, err := transport.Send(context.Background(), &Request{Component: "tools", Method: "panic"})
	if err == nil || strings.Contains(err.Error(), boundaryCanary) {
		t.Fatal("panic diagnostic escaped")
	}
}

func TestTransportSecretBoundaryHTTP(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_API_TOKEN", boundaryCanary)
	// HTTP diagnostics use an inherited operator value. Task-token HTTP use is
	// independently refused; it must not be enabled just to exercise redaction.
	t.Setenv(coreplugin.TaskTokenEnvKey, "")
	if err := os.Unsetenv(coreplugin.TaskTokenEnvKey); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			data, _ := json.Marshal(boundaryError())
			_, _ = fmt.Fprintf(w, "event: done\ndata: {\"error\":%s}\n\n", data)
			return
		}
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		resp := boundaryReply(method)
		if resp.Error != nil {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(resp.Error)
		} else {
			_, _ = w.Write(resp.Result)
		}
	}))
	defer server.Close()
	transport := NewHTTPTransport(server.URL)
	for _, method := range boundaryMethods {
		resp, err := transport.Send(context.Background(), &Request{Component: method[0], Method: method[1]})
		if err == nil || (resp != nil && resp.Error == nil) || strings.Contains(err.Error(), boundaryCanary) {
			t.Fatal("serialized HTTP error body escaped")
		}
	}
	// Raw HTTP status bodies retain their existing message shape.
	_, err := transport.Send(context.Background(), &Request{Component: "tools", Method: "control"})
	if err == nil || !strings.Contains(err.Error(), "plain control") || strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatal("nonsecret HTTP diagnostic changed")
	}
	resp, err := transport.Send(context.Background(), &Request{Component: "tools", Method: "success"})
	if err != nil || string(resp.Result) != `{"requested":"`+boundaryCanary+`"}` {
		t.Fatal("HTTP success data changed")
	}
	resp, err = transport.SendStream(context.Background(), &Request{Component: "tools", Method: "evaluate_stream"}, nil)
	assertBoundaryError(t, resp, err)
	// Non-OK SendStream bodies are already JSON-serialized too.
	failure := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(boundaryError())
	}))
	defer failure.Close()
	_, err = NewHTTPTransport(failure.URL).SendStream(context.Background(), &Request{Component: "tools"}, nil)
	if err == nil || strings.Contains(err.Error(), boundaryCanary) {
		t.Fatal("JSON streaming error body escaped")
	}
}

func TestTransportTaskTokenAdmission(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1) }))
	defer server.Close()
	transport := NewHTTPTransport(server.URL)
	var tokenCalls int
	transport.SetTokenFunc(func(context.Context) (string, error) { tokenCalls++; return "synthetic-operator-token", nil })
	embedded := NewEmbeddedTransport()
	var handlerCalls int
	if err := embedded.RegisterHandler("tools", "handle", func(context.Context, json.RawMessage) (json.RawMessage, error) { handlerCalls++; return nil, nil }); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{boundaryCanary, `synthetic"token`, `synthetic\token`, ""} {
		t.Setenv(coreplugin.TaskTokenEnvKey, value)
		for _, stream := range []bool{false, true} {
			var err error
			if stream {
				_, err = transport.SendStream(context.Background(), &Request{Component: "tools"}, nil)
			} else {
				_, err = transport.Send(context.Background(), &Request{Component: "tools"})
			}
			var pe *ProtocolError
			if !errors.As(err, &pe) {
				t.Fatal("untyped HTTP task-token refusal")
			}
			kind := "invalid_task_token"
			if value == boundaryCanary {
				kind = "task_token_transport_unsupported"
			}
			if pe.ErrorKind() != kind {
				t.Fatalf("unexpected refusal kind: %s", pe.ErrorKind())
			}
		}
		if value != boundaryCanary {
			_, err := embedded.Send(context.Background(), &Request{Component: "tools", Method: "handle"})
			var pe *ProtocolError
			if !errors.As(err, &pe) || pe.ErrorKind() != "invalid_task_token" {
				t.Fatal("embedded accepted invalid inherited task token")
			}
		}
	}
	if requests.Load() != 0 || tokenCalls != 0 || handlerCalls != 0 {
		t.Fatal("refused credential reached a callback or network")
	}
	// A direct transport overlay must be validated before starting a subprocess.
	self, _ := os.Executable()
	t.Setenv(coreplugin.TaskTokenEnvKey, boundaryCanary)
	direct := NewStdioTransportNamed(self, "boundary", "-test.run=^TestTransportSecretBoundaryChild$", "--", "boundary-child")
	direct.SetEnv(coreplugin.TaskTokenEnvKey, `synthetic"token`)
	err := direct.Start()
	defer func() { _ = direct.Close() }()
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.ErrorKind() != "invalid_task_token" {
		t.Fatal("invalid final stdio environment accepted")
	}
	if direct.cmd.Process != nil {
		t.Fatal("invalid stdio token started a process")
	}
}

func TestTransportSecretBoundaryHandshake(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_API_TOKEN", boundaryCanary)
	var logs bytes.Buffer
	transport := NewStdioTransport("unused", "boundary")
	transport.reader = wire.NewReader(strings.NewReader(`{"type":"` + boundaryCanary + `"}` + "\n"))
	_, err := readInitResponse(transport, slog.New(slog.NewTextHandler(&logs, nil)), time.Second)
	if err == nil || strings.Contains(err.Error()+logs.String(), boundaryCanary) {
		t.Fatal("handshake diagnostic escaped")
	}
}

func TestTransportSecretBoundaryStreamDataAndProgress(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_API_TOKEN", boundaryCanary)
	t.Setenv(coreplugin.TaskTokenEnvKey, "")
	if err := os.Unsetenv(coreplugin.TaskTokenEnvKey); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		progress, _ := json.Marshal(SSEProgress{Percentage: 50, Message: boundaryCanary})
		_, _ = fmt.Fprintf(w, "event: progress\ndata: %s\n\n", progress)
		_, _ = fmt.Fprintf(w, "event: finding\ndata: {\"requested\":%q}\n\n", boundaryCanary)
		result := boundaryReply("success")
		if strings.HasPrefix(r.URL.Path, "/control/") {
			result = boundaryReply("control")
		}
		data, _ := json.Marshal(result)
		_, _ = fmt.Fprintf(w, "event: done\ndata: %s\n\n", data)
	}))
	defer server.Close()
	for _, scenario := range []string{"success", "control"} {
		var diagnostics, progressFrame, finding string
		ctx := WithProgress(context.Background(), func(s string) { diagnostics += s })
		resp, err := NewHTTPTransport(server.URL+"/"+scenario).SendStream(ctx, &Request{Component: "tools"}, func(event SSEEvent) {
			switch event.Type {
			case "progress":
				progressFrame += string(event.Data)
			case "finding":
				finding += string(event.Data)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if diagnostics == "" || progressFrame == "" || strings.Contains(diagnostics+progressFrame, boundaryCanary) {
			t.Fatal("stream diagnostic value escaped")
		}
		if finding != `{"requested":"`+boundaryCanary+`"}` {
			t.Fatal("successful intermediate data was rewritten")
		}
		if scenario == "success" {
			if string(resp.Result) != `{"requested":"`+boundaryCanary+`"}` {
				t.Fatal("terminal successful data changed")
			}
		} else {
			if resp.Error == nil || resp.Error.Message != "plain control" {
				t.Fatal("nonsecret stream error changed")
			}
		}
	}
}

func TestTransportSecretBoundaryHandshakeData(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_API_TOKEN", boundaryCanary)
	// Production transport startup registers inherited secrets before logging.
	if _, err := requestSecretInventory(nil, os.Environ()); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	// A compatible minor-version mismatch emits the metadata warning.
	data, _ := json.Marshal(InitResponse{Type: TypeInitResponse, Name: boundaryCanary, Version: "1.0.0", ProtocolVersion: "1.0", Components: []string{"tools"}})
	transport := NewStdioTransport("unused")
	transport.reader = wire.NewReader(bytes.NewReader(append(data, '\n')))
	resp, err := readInitResponse(transport, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), time.Second)
	if err != nil || resp.Name != boundaryCanary {
		t.Fatal("successful handshake identity data changed")
	}
	if !strings.Contains(logs.String(), "[REDACTED]") || strings.Contains(logs.String(), boundaryCanary) {
		t.Fatal("handshake metadata log escaped")
	}
}

func TestHTTPTaskTokenAuthReferenceUnsupported(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, present := range []bool{false, true} {
		t.Setenv(coreplugin.TaskTokenEnvKey, boundaryCanary)
		if !present {
			if err := os.Unsetenv(coreplugin.TaskTokenEnvKey); err != nil {
				t.Fatal(err)
			}
		}
		_, err := NewHTTPTransportWithAuth("http://127.0.0.1:1", &AuthConfig{Type: "bearer", TokenEnv: coreplugin.TaskTokenEnvKey}, true)
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Code != "FORBIDDEN" || pe.ErrorKind() != "task_token_transport_unsupported" || pe.Details["transport"] != "http" {
			t.Fatal("HTTP task token_env was accepted")
		}
	}
}

// SSE and embedded handlers have no separately installable CLI command surface.
// Exercise their actual public host transport entry points in a built consumer
// process as well as the real CLI stdio/HTTP command tests.
func TestTransportBoundaryConsumerChild(t *testing.T) {
	backend := os.Getenv("WEFT_TEST_BOUNDARY_BACKEND")
	if backend == "" {
		return
	}
	logger := slog.New(NewSecretLogHandler(slog.NewTextHandler(os.Stderr, nil), os.Environ()))
	var resp *Response
	var err error
	if backend == "embedded" {
		transport := NewEmbeddedTransport()
		if transport.RegisterHandler("tools", "handle", func(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, boundaryError() }) != nil {
			os.Exit(2)
		}
		resp, err = transport.Send(context.Background(), &Request{Component: "tools", Method: "handle"})
	} else {
		resp, err = NewHTTPTransport(os.Getenv("WEFT_TEST_BOUNDARY_ENDPOINT")).SendStream(context.Background(), &Request{Component: "tools", Method: "evaluate_stream"}, nil)
	}
	if err == nil && resp != nil {
		err = resp.Error
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) {
		os.Exit(2)
	}
	logger.Error("consumer refusal", "error", err)
	if json.NewEncoder(os.Stdout).Encode(pe) != nil {
		os.Exit(2)
	}
	fmt.Fprintln(os.Stderr, err)
	os.Exit(0)
}

func TestTransportSecretBoundaryProcessCaptures(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_API_TOKEN", boundaryCanary)
	t.Setenv(coreplugin.TaskTokenEnvKey, "")
	if err := os.Unsetenv(coreplugin.TaskTokenEnvKey); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := json.Marshal(Response{Type: TypeResponse, Error: boundaryError()})
		_, _ = fmt.Fprintf(w, "event: done\ndata: %s\n\n", data)
	}))
	defer server.Close()
	for _, backend := range []string{"embedded", "sse"} {
		t.Run(backend, func(t *testing.T) {
			t.Setenv("WEFT_TEST_BOUNDARY_BACKEND", backend)
			t.Setenv("WEFT_TEST_BOUNDARY_ENDPOINT", server.URL)
			directory := t.TempDir()
			root, err := os.OpenRoot(directory)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			file, err := root.OpenFile("host.log", os.O_CREATE|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, self, "-test.run=^TestTransportBoundaryConsumerChild$")
			command.Env = os.Environ()
			command.Dir = directory
			var stdout, stderr bytes.Buffer
			command.Stdout = &stdout
			command.Stderr = io.MultiWriter(&stderr, file)
			result := command.Run()
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			if result != nil {
				t.Fatalf("consumer fixture failed: %v", result)
			}
			data, err := os.ReadFile(filepath.Join(directory, "host.log"))
			if err != nil {
				t.Fatal(err)
			}
			if stdout.Len() == 0 || stderr.Len() == 0 || len(data) == 0 {
				t.Fatal("missing process capture")
			}
			if strings.Contains(stdout.String()+stderr.String()+string(data), boundaryCanary) {
				t.Fatal("known inherited token escaped built consumer output/log")
			}
		})
	}
}

func TestTransportSecretBoundaryProgressRecord(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_API_TOKEN", boundaryCanary)
	t.Setenv(coreplugin.TaskTokenEnvKey, "")
	if err := os.Unsetenv(coreplugin.TaskTokenEnvKey); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"message":"ok","diagnostic":"` + boundaryCanary + `"}`, `malformed-` + boundaryCanary} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprintf(w, "event: progress\ndata: %s\n\nevent: done\ndata: {\"result\":{}}\n\n", raw)
		}))
		var diagnostic string
		_, err := NewHTTPTransport(server.URL).SendStream(context.Background(), &Request{Component: "tools"}, func(event SSEEvent) { diagnostic += string(event.Data) })
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
		if diagnostic == "" || strings.Contains(diagnostic, boundaryCanary) {
			t.Fatal("known value escaped a progress log record")
		}
	}
}

// This inventory is deliberately limited to the concrete host ingress methods;
// it guards adapter conformance without altering the shared framing package.
func TestTransportSecretBoundaryIngressInventory(t *testing.T) {
	inventory := map[string][]string{
		"transport_stdio.go": {"Send"}, "transport_http.go": {"Send"},
		"transport_stdio_send.go": {"sendPrepared"},
		"transport_embedded.go":   {"Send"}, "sse.go": {"SendStream"},
		"handshake.go":       {"readInitResponse", "readInitResponseContext"},
		"runtime_context.go": {"Send"},
	}
	delegates := map[string]map[string]string{
		"transport_stdio.go": {"Send": "sendPrepared"},
		"handshake.go":       {"readInitResponse": "readInitResponseContext"},
		"runtime_context.go": {"Send": "Transport.Send"},
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		file := entry.Name()
		if !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			continue
		}
		for _, declaration := range parseGoFile(t, file).Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || (fn.Name.Name != "Send" && fn.Name.Name != "SendStream") {
				continue
			}
			// Recovery delegates to the concrete stdio boundary and adds host errors.
			if file == "transport_stdio_recovery.go" && fn.Name.Name == "Send" {
				continue
			}
			if _, known := inventory[file]; !known {
				t.Errorf("new ingress %s %s needs a sanitizer and backend test row", file, fn.Name.Name)
			}
		}
	}
	for file, methods := range inventory {
		parsed := parseGoFile(t, file)
		for _, method := range methods {
			found := false
			target := "sanitizePluginIngress"
			if helper := delegates[file][method]; helper != "" {
				target = helper
			}
			for _, declaration := range parsed.Decls {
				fn, ok := declaration.(*ast.FuncDecl)
				if !ok || fn.Name.Name != method {
					continue
				}
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok {
						return true
					}
					switch name := call.Fun.(type) {
					case *ast.Ident:
						found = found || name.Name == target
					case *ast.SelectorExpr:
						part := name.Sel.Name
						if receiver, ok := name.X.(*ast.SelectorExpr); ok {
							part = receiver.Sel.Name + "." + part
						}
						found = found || part == target
					}
					return true
				})
			}
			if !found {
				t.Errorf("%s %s bypasses required ingress call %s", file, method, target)
			}
		}
	}
}

func TestEmbeddedProgressSecretBoundary(t *testing.T) {
	t.Setenv("WEFT_API_TOKEN", boundaryCanary)
	var captured bytes.Buffer
	ctx := WithProgress(t.Context(), func(message string) { captured.WriteString(message) })
	tr := NewEmbeddedTransport()
	if err := tr.RegisterHandler("tools", "handle", func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
		if _, err := wire.RuntimeContextFromContext(ctx); err != nil {
			return nil, err
		}
		ProgressFromContext(ctx)("progress " + boundaryCanary)
		return json.RawMessage(`{"requested":"` + boundaryCanary + `"}`), nil
	}); err != nil {
		t.Fatal(err)
	}
	pm := NewPluginManager()
	manifest := &Manifest{Name: "boundary", Components: NewComponentMap(map[string]*Component{"tools": {Enabled: true}})}
	pm.LoadEmbeddedWithTransport(manifest, tr)
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatal(err)
	}
	target := pm.BindToolRuntimeContext(tr, ServingPluginIdentity{ID: manifest.Name, Origin: SourceEmbedded})
	result, err := target.Send(ctx, &Request{Component: "tools", Method: "handle"})
	if err != nil {
		t.Fatal(err)
	}
	if captured.String() != "progress [REDACTED]" {
		t.Fatal("raw inherited secret escaped embedded progress callback")
	}
	if !bytes.Contains(result.Result, []byte(boundaryCanary)) {
		t.Fatal("successful payload rewritten")
	}
}
