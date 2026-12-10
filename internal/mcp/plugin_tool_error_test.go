package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/plugin"
)

type errorMCPTransport struct {
	response       *plugin.Response
	err            error
	waitForContext bool
	sendCalls      int
}

func (t *errorMCPTransport) Send(ctx context.Context, _ *plugin.Request) (*plugin.Response, error) {
	t.sendCalls++
	if t.waitForContext {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return t.response, t.err
}

func (*errorMCPTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (*errorMCPTransport) Close() error { return nil }

func TestPluginProxyToolHandleRendersResponseProtocolError(t *testing.T) {
	tests := []struct {
		name        string
		details     map[string]any
		wantDetails bool
	}{
		{
			name:        "with details",
			details:     map[string]any{"next_action": "run `weft auth login`"},
			wantDetails: true,
		},
		{
			name: "without details",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transport := &errorMCPTransport{response: &plugin.Response{Error: &plugin.ProtocolError{
				Code:    "UNAUTHORIZED",
				Message: "authentication expired",
				Details: tt.details,
			}}}
			result := callErrorProxyTool(t, transport, time.Second)
			envelope := decodeProtocolErrorResult(t, result)

			if envelope.Code != "UNAUTHORIZED" || envelope.Message != "authentication expired" {
				t.Errorf("envelope = %#v", envelope)
			}
			if tt.wantDetails {
				if envelope.Details["next_action"] != "run `weft auth login`" {
					t.Errorf("details = %#v", envelope.Details)
				}
			} else {
				content := result.Content[0].(gomcp.TextContent)
				var raw map[string]json.RawMessage
				if err := json.Unmarshal([]byte(content.Text), &raw); err != nil {
					t.Fatalf("unmarshal raw envelope: %v", err)
				}
				if _, present := raw["details"]; present {
					t.Errorf("details key present in %q, want omitted", content.Text)
				}
			}
		})
	}
}

func TestPluginProxyToolHandleRendersTransportProtocolError(t *testing.T) {
	transport := &errorMCPTransport{err: fmt.Errorf("send context: %w", &plugin.ProtocolError{
		Code:    "CONFLICT",
		Message: "version mismatch",
		Details: map[string]any{"next_action": "re-read and retry"},
	})}
	envelope := decodeProtocolErrorResult(t, callErrorProxyTool(t, transport, time.Second))

	if envelope.Code != "CONFLICT" || envelope.Message != "version mismatch" {
		t.Errorf("envelope = %#v", envelope)
	}
	if envelope.Details["next_action"] != "re-read and retry" {
		t.Errorf("details = %#v", envelope.Details)
	}
}

func TestPluginProxyToolHandleRendersTimeout(t *testing.T) {
	transport := &errorMCPTransport{waitForContext: true}
	envelope := decodeProtocolErrorResult(t, callErrorProxyTool(t, transport, time.Millisecond))

	if envelope.Code != "TIMEOUT" {
		t.Errorf("code = %q, want TIMEOUT", envelope.Code)
	}
	if envelope.Message != `plugin tool "projects" timed out after 1ms` {
		t.Errorf("message = %q", envelope.Message)
	}
	if envelope.Details["next_action"] != "retry when the owning plugin is responsive" {
		t.Errorf("details = %#v", envelope.Details)
	}
}

func TestPluginProxyToolHandleRendersProviderUnavailable(t *testing.T) {
	transport := &errorMCPTransport{err: errors.New("connection closed")}
	envelope := decodeProtocolErrorResult(t, callErrorProxyTool(t, transport, time.Second))

	if envelope.Code != "PROVIDER_UNAVAILABLE" {
		t.Errorf("code = %q, want PROVIDER_UNAVAILABLE", envelope.Code)
	}
	if envelope.Message != `plugin tool "projects" unavailable: connection closed` {
		t.Errorf("message = %q", envelope.Message)
	}
	if envelope.Details["next_action"] != "check that the owning plugin is active and retry" {
		t.Errorf("details = %#v", envelope.Details)
	}
}

func TestPluginProxyToolHandleMarksCLIControlFailure(t *testing.T) {
	control := plugin.CLIControl{
		Stdout:   `{"operation":"verify","exit_code":1,"current":false,"findings":[{"code":"stale_region","severity":"HIGH"}]}` + "\n",
		ExitCode: 1,
		Error:    "doc-regions verify reported 1 finding(s)",
	}
	wire, err := json.Marshal(plugin.CLIControlEnvelope{CLI: &control})
	if err != nil {
		t.Fatal(err)
	}
	transport := &errorMCPTransport{response: &plugin.Response{Result: wire}}
	result := callErrorProxyTool(t, transport, time.Second)
	envelope := decodeProtocolErrorResult(t, result)

	if envelope.Code != "PLUGIN_EXIT" || envelope.Message != control.Error {
		t.Fatalf("envelope = %#v", envelope)
	}
	if envelope.Details["exit_code"] != float64(1) {
		t.Fatalf("exit_code = %#v, want 1", envelope.Details["exit_code"])
	}
	report, ok := envelope.Details["result"].(map[string]any)
	if !ok || report["current"] != false {
		t.Fatalf("structured result = %#v", envelope.Details["result"])
	}
	findings, ok := report["findings"].([]any)
	if !ok || len(findings) != 1 {
		t.Fatalf("findings = %#v", report["findings"])
	}
	finding, ok := findings[0].(map[string]any)
	if !ok || finding["code"] != "stale_region" || finding["severity"] != "HIGH" {
		t.Fatalf("finding = %#v", findings[0])
	}
}

func TestPluginProxyToolHandleRendersParamsMarshalFailure(t *testing.T) {
	transport := &errorMCPTransport{}
	tool := NewPluginProxyTool("projects", "Manage projects", map[string]any{"type": "object"}, transport, "tools", time.Second)
	req := gomcp.CallToolRequest{}
	req.Params.Name = "projects"
	req.Params.Arguments = map[string]any{"unencodable": make(chan int)}

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	envelope := decodeProtocolErrorResult(t, result)

	if envelope.Code != "INTERNAL_ERROR" {
		t.Errorf("code = %q, want INTERNAL_ERROR", envelope.Code)
	}
	if !strings.Contains(envelope.Message, "json: unsupported type: chan int") {
		t.Errorf("message = %q, want channel marshal failure", envelope.Message)
	}
	if envelope.Details["next_action"] != "report this: the tool arguments could not be encoded for the plugin" {
		t.Errorf("details = %#v", envelope.Details)
	}
	if transport.sendCalls != 0 {
		t.Errorf("transport Send calls = %d, want 0; marshal failure must occur before transport", transport.sendCalls)
	}
}

func TestProtocolErrorResultMarshalFailurePreservesMessage(t *testing.T) {
	result := protocolErrorResult("CUSTOM", "plain fallback", map[string]any{"bad": make(chan int)})
	if !result.IsError {
		t.Fatal("result is not marked as an error")
	}
	text, ok := result.Content[0].(gomcp.TextContent)
	if !ok {
		t.Fatalf("content = %T, want mcp.TextContent", result.Content[0])
	}
	if text.Text != "plain fallback" {
		t.Errorf("text = %q, want bare fallback message", text.Text)
	}
}

func callErrorProxyTool(t *testing.T, transport plugin.Transport, timeout time.Duration) *gomcp.CallToolResult {
	t.Helper()
	tool := NewPluginProxyTool("projects", "Manage projects", map[string]any{"type": "object"}, transport, "tools", timeout)
	req := gomcp.CallToolRequest{}
	req.Params.Name = "projects"
	req.Params.Arguments = map[string]any{"action": "list"}
	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	return result
}

func decodeProtocolErrorResult(t *testing.T, result *gomcp.CallToolResult) plugin.ProtocolError {
	t.Helper()
	if result == nil || !result.IsError {
		t.Fatalf("result = %#v, want MCP error", result)
	}
	if len(result.Content) != 1 {
		t.Fatalf("content length = %d, want 1", len(result.Content))
	}
	content, ok := result.Content[0].(gomcp.TextContent)
	if !ok {
		t.Fatalf("content = %T, want mcp.TextContent", result.Content[0])
	}
	if strings.ContainsAny(content.Text, "\r\n") {
		t.Errorf("rendered protocol error is not a compact single line: %q", content.Text)
	}
	var envelope plugin.ProtocolError
	if err := json.Unmarshal([]byte(content.Text), &envelope); err != nil {
		t.Fatalf("unmarshal protocol error %q: %v", content.Text, err)
	}
	return envelope
}

func TestPluginProxyToolPreservesMigrationRecoveryPaths(t *testing.T) {
	paths := map[string]any{
		"backup_db":   "/project/.weft/source.backup",
		"archive_dir": "/project/.weft/archived",
		"staging_dir": "/project/.weft/staging",
	}
	transport := &errorMCPTransport{response: &plugin.Response{Error: &plugin.ProtocolError{
		Code:    "INTERNAL_ERROR",
		Message: "maintenance teardown failed",
		Details: map[string]any{"error_kind": "maintenance_finish_failed", "project_store_result": paths},
	}}}
	result := callErrorProxyTool(t, transport, time.Second)
	envelope := decodeProtocolErrorResult(t, result)
	report, ok := envelope.Details["project_store_result"].(map[string]any)
	if !result.IsError || !ok {
		t.Fatalf("migration recovery result missing from error: %#v", envelope)
	}
	for field, path := range paths {
		if report[field] != path {
			t.Errorf("%s = %v, want %v", field, report[field], path)
		}
	}
}
