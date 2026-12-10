package pluginproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os/exec"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/plugin"
)

func TestDispatch_EnvelopeShape(t *testing.T) {
	transport := &fakeTransport{}
	var stdout, stderr bytes.Buffer
	err := dispatch(context.Background(), testTool(actionSchema(), transport), map[string]any{
		"action":  "echo",
		"message": "hello",
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("dispatch: %v\nstderr=%s", err, stderr.String())
	}

	if transport.lastReq.Type != plugin.TypeRequest {
		t.Fatalf("Type = %q, want %q", transport.lastReq.Type, plugin.TypeRequest)
	}
	if transport.lastReq.Component != "tools" || transport.lastReq.Method != "handle" {
		t.Fatalf("route = %s/%s, want tools/handle", transport.lastReq.Component, transport.lastReq.Method)
	}
	var envelope struct {
		Tool      string         `json:"tool"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(transport.lastReq.Params, &envelope); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if envelope.Tool != "probe" {
		t.Fatalf("tool = %q, want probe", envelope.Tool)
	}
	if envelope.Arguments["action"] != "echo" || envelope.Arguments["message"] != "hello" {
		t.Fatalf("arguments = %#v", envelope.Arguments)
	}
}

func TestDispatch_SuccessRendersJSON(t *testing.T) {
	transport := &fakeTransport{
		resp: &plugin.Response{Type: plugin.TypeResponse, Result: json.RawMessage(`{"status":"ok"}`)},
	}
	var stdout, stderr bytes.Buffer
	err := dispatch(context.Background(), testTool(actionSchema(), transport), map[string]any{"action": "status"}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("dispatch: %v\nstderr=%s", err, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != `{"status":"ok"}` {
		t.Fatalf("stdout = %q", got)
	}
}

func TestDispatch_CLIControlRendersStreamsAndPreservesExitCode(t *testing.T) {
	transport := &fakeTransport{
		resp: &plugin.Response{Type: plugin.TypeResponse, Result: json.RawMessage(`{
			"_weft_cli":{"stdout":"{\"code\":\"stale\"}\n","stderr":"limited coverage\n","exit_code":2,"error":"verification unavailable"}
		}`)},
	}
	var stdout, stderr bytes.Buffer
	err := dispatch(context.Background(), testTool(actionSchema(), transport), map[string]any{"action": "status"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected controlled failure")
	}
	if got := stdout.String(); got != "{\"code\":\"stale\"}\n" {
		t.Fatalf("stdout = %q", got)
	}
	if got := stderr.String(); got != "limited coverage\n" {
		t.Fatalf("stderr = %q", got)
	}
	var coded interface{ ExitCode() int }
	if !errors.As(err, &coded) || coded.ExitCode() != 2 {
		t.Fatalf("error = %#v, want ExitCode() == 2", err)
	}
}

func TestDispatch_CLIControlExitZeroDoesNotLeakEnvelope(t *testing.T) {
	transport := &fakeTransport{
		resp: &plugin.Response{Type: plugin.TypeResponse, Result: json.RawMessage(`{"_weft_cli":{"stdout":"done\n","exit_code":0}}`)},
	}
	var stdout, stderr bytes.Buffer
	if err := dispatch(context.Background(), testTool(actionSchema(), transport), map[string]any{"action": "status"}, &stdout, &stderr); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if stdout.String() != "done\n" || stderr.Len() != 0 {
		t.Fatalf("stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestDispatch_ProtocolErrorRendersOODA(t *testing.T) {
	transport := &fakeTransport{
		err: &plugin.ProtocolError{
			Code:    "INVALID_PARAMS",
			Message: "bad input",
			Details: map[string]any{
				"next_action": "fix input",
			},
		},
	}
	var stdout, stderr bytes.Buffer
	err := dispatch(context.Background(), testTool(actionSchema(), transport), map[string]any{"action": "status"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error")
	}
	got := decodeOODA(t, stderr.String())
	if got.Code != "INVALID_PARAMS" || got.Message != "bad input" {
		t.Fatalf("OODA = %#v", got)
	}
	if got.Details["next_action"] != "fix input" {
		t.Fatalf("details = %#v", got.Details)
	}
}

func TestDispatch_TransportUnavailable(t *testing.T) {
	transport := &fakeTransport{err: errOffline()}
	var stdout, stderr bytes.Buffer
	err := dispatch(context.Background(), testTool(actionSchema(), transport), map[string]any{"action": "status"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error")
	}
	got := decodeOODA(t, stderr.String())
	if got.Code != "PROVIDER_UNAVAILABLE" {
		t.Fatalf("code = %q, want PROVIDER_UNAVAILABLE", got.Code)
	}
}

func TestDispatch_TimeoutRendersTIMEOUT(t *testing.T) {
	transport := &fakeTransport{wait: true}
	bt := testTool(actionSchema(), transport)
	bt.Timeout = time.Millisecond
	var stdout, stderr bytes.Buffer
	err := dispatch(context.Background(), bt, map[string]any{"action": "status"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error")
	}
	got := decodeOODA(t, stderr.String())
	if got.Code != "TIMEOUT" {
		t.Fatalf("code = %q, want TIMEOUT", got.Code)
	}
}

func TestDispatch_NoSilentLocalFallback(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "-f", "{{if eq .ImportPath \"wefthq.dev/weft/internal/cli/pluginproxy\"}}{{join .Imports \"\\n\"}}{{end}}", ".")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "wefthq.dev/weft/internal/service") {
		t.Fatalf("pluginproxy directly imports internal/service:\n%s", out)
	}
}

func TestDispatch_SchemaMismatchRendersINVALID_PARAMS(t *testing.T) {
	transport := &fakeTransport{}
	var stdout, stderr bytes.Buffer
	err := dispatch(context.Background(), testTool(actionSchema(), transport), map[string]any{"bad": math.NaN()}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error")
	}
	got := decodeOODA(t, stderr.String())
	if got.Code != "INVALID_PARAMS" {
		t.Fatalf("code = %q, want INVALID_PARAMS", got.Code)
	}
	if transport.lastReq != nil {
		t.Fatal("transport should not be called after argument marshal failure")
	}
}

func decodeOODA(t *testing.T, raw string) plugin.ProtocolError {
	t.Helper()
	var got plugin.ProtocolError
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("unmarshal OODA: %v\n%s", err, raw)
	}
	return got
}
