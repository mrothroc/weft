package mcp

import (
	"context"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"wefthq.dev/weft/internal/capability"
)

// Tool defines the interface that all MCP tools must implement.
type Tool interface {
	Definition() gomcp.Tool
	Handle(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error)
}

// Register adds one or more tools to the given MCP server. The stale-binary
// watcher is initialised from the running executable; callers that need to
// inject a different one should use RunWithCapabilities directly.
func Register(s *server.MCPServer, tools ...Tool) {
	counter := detectEscalationHintCounter(tools)
	snapshotter := detectWorkerLaneSnapshotter(tools)
	watcher := newStaleBinaryWatcher()
	reg := capability.New()
	for _, t := range tools {
		s.AddTool(t.Definition(), composeToolHandlerDecorators(t, counter, snapshotter, watcher, reg))
	}
}

// SendProgress sends a progress notification to the MCP client via the
// session's notification channel. Safe to call from any goroutine during
// a tool handler execution. Returns silently if no session is available.
func SendProgress(ctx context.Context, message string) {
	session := server.ClientSessionFromContext(ctx)
	if session == nil || !session.Initialized() {
		return
	}

	notification := gomcp.JSONRPCNotification{
		JSONRPC: gomcp.JSONRPC_VERSION,
		Notification: gomcp.Notification{
			Method: "notifications/message",
			Params: gomcp.NotificationParams{
				AdditionalFields: map[string]any{
					"level":  "info",
					"logger": "weft",
					"data":   message,
				},
			},
		},
	}

	// Non-blocking send — drop the message if the channel is full.
	select {
	case session.NotificationChannel() <- notification:
	default:
	}
}
