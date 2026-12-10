package mcp

import (
	"context"
	"encoding/json"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"wefthq.dev/weft/internal/plugin"
)

type exactIntegerCaptureKey struct{}

type exactIntegerCapture struct {
	name      string
	arguments json.RawMessage
}

// The SDK stdio listener processes one request through its terminal hooks
// before reading the next. Each listener owns its own capture.
func installExactIntegerCapture(hooks *server.Hooks, stdio *server.StdioServer) {
	stdio.SetContextFunc(func(ctx context.Context) context.Context {
		return context.WithValue(ctx, exactIntegerCaptureKey{}, &exactIntegerCapture{})
	})
	hooks.AddOnRequestInitialization(func(ctx context.Context, _ any, message any) error {
		capture, _ := ctx.Value(exactIntegerCaptureKey{}).(*exactIntegerCapture)
		if capture == nil {
			return nil
		}
		*capture = exactIntegerCapture{}
		raw, ok := message.(json.RawMessage)
		if !ok {
			return nil
		}
		var call struct {
			Method gomcp.MCPMethod `json:"method"`
			Params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(raw, &call) == nil && call.Method == gomcp.MethodToolsCall {
			capture.name, capture.arguments = call.Params.Name, call.Params.Arguments
		}
		return nil
	})
	hooks.AddOnSuccess(func(ctx context.Context, _ any, _ gomcp.MCPMethod, _, _ any) {
		clearExactIntegerCapture(ctx)
	})
	hooks.AddOnError(func(ctx context.Context, _ any, _ gomcp.MCPMethod, _ any, _ error) {
		clearExactIntegerCapture(ctx)
	})
}

func clearExactIntegerCapture(ctx context.Context) {
	if capture, ok := ctx.Value(exactIntegerCaptureKey{}).(*exactIntegerCapture); ok {
		*capture = exactIntegerCapture{}
	}
}

func (t *PluginProxyTool) restoreExactIntegerArguments(ctx context.Context, args map[string]any) {
	if capture, ok := ctx.Value(exactIntegerCaptureKey{}).(*exactIntegerCapture); ok && capture.name == t.name {
		plugin.RestoreExactIntegerArguments(args, capture.arguments, t.schema)
	}
}
