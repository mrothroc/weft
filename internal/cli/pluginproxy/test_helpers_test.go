package pluginproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

type fakeTransport struct {
	lastReq *plugin.Request
	resp    *plugin.Response
	err     error
	wait    bool
	send    func(context.Context, *plugin.Request) (*plugin.Response, error)
}

func (f *fakeTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	f.lastReq = req
	if f.send != nil {
		return f.send(ctx, req)
	}
	if f.wait {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.resp != nil {
		return f.resp, nil
	}
	return &plugin.Response{Type: plugin.TypeResponse, Result: json.RawMessage(`{"ok":true}`), RequestID: req.RequestID}, nil
}

func (f *fakeTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (f *fakeTransport) Close() error { return nil }

func testTool(schema map[string]any, transport plugin.Transport) app.ActiveBundleTool {
	return app.ActiveBundleTool{
		Name:        "probe",
		Description: "Probe command",
		Schema:      schema,
		Component:   "tools",
		Timeout:     time.Second,
		OwnerPlugin: "owner",
		Transport:   transport,
	}
}

func actionSchema() map[string]any {
	return map[string]any{
		"type":     "object",
		"required": []any{"action"},
		"properties": map[string]any{
			"action":  map[string]any{"type": "string", "enum": []any{"status", "echo"}},
			"message": map[string]any{"type": "string", "description": "Message to send"},
		},
	}
}

func bareSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{"type": "string"},
		},
	}
}

func executeCommand(t *testing.T, cmd *cobra.Command, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func requireProtocolJSON(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal params: %v\n%s", err, raw)
	}
	return got
}

func errOffline() error {
	return errors.New("offline")
}

// runWeftLocalUpdate builds the named tool from the real weft-local schema,
// executes `<tool> update` with the given args, and returns the arguments the
// proxy routed to the plugin (the captured tool envelope).
func runWeftLocalUpdate(t *testing.T, tool string, args ...string) map[string]any {
	t.Helper()
	rawSchema := loadWeftLocalToolSchema(t, tool)
	var captured map[string]any
	transport := &fakeTransport{send: func(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
		envelope := decodeToolEnvelope(t, req.Params)
		captured = envelope.Arguments
		raw, _ := json.Marshal(envelope.Arguments)
		return &plugin.Response{Type: plugin.TypeResponse, Result: raw, RequestID: req.RequestID}, nil
	}}
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	if err := Register(root, []app.ActiveBundleTool{{
		Name:          tool,
		Description:   tool + " fixture",
		Schema:        mcp.FlattenPluginSchema(rawSchema),
		ActionSchemas: mcp.ActionSchemasByName(rawSchema),
		Component:     "tools",
		Timeout:       time.Second,
		OwnerPlugin:   "weft-local",
		Transport:     transport,
	}}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	full := append([]string{tool, "update"}, args...)
	stdout, stderr, err := executeCommand(t, root, full...)
	if err != nil {
		t.Fatalf("execute %v: %v\nstdout=%s\nstderr=%s", full, err, stdout, stderr)
	}
	if captured == nil {
		t.Fatalf("no request captured for %v", full)
	}
	return captured
}
