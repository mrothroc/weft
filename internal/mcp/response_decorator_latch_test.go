package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/plugin"
)

type failingEscalationCounter struct{ err error }

func (c failingEscalationCounter) CountPendingEscalations(context.Context) (int, error) {
	return 0, c.err
}

func TestEscalationDecorator_RestartLatchIsToolError(t *testing.T) {
	for name, failure := range map[string]error{
		"restart-required": fmt.Errorf("count: %w", &plugin.DaemonBindingsChangedError{Surface: "escalation hint", Reason: "owner changed"}),
		"transient":        errors.New("temporary count failure"),
	} {
		t.Run(name, func(t *testing.T) {
			tool := staticTextTool{name: "plain", text: "original result"}
			handler := wrapToolHandlerWithEscalationHint(tool, tool.Handle, failingEscalationCounter{failure})
			result, err := handler(context.Background(), gomcp.CallToolRequest{})
			if err != nil || result == nil {
				t.Fatalf("handler result=%v error=%v", result, err)
			}
			text := result.Content[0].(gomcp.TextContent).Text
			if name == "restart-required" {
				if !result.IsError || !strings.Contains(text, failure.Error()) {
					t.Fatalf("restart latch must replace success with tool error; result=%+v", result)
				}
			} else if result.IsError || text != "original result" {
				t.Fatalf("transient count failure must retain successful result; got %+v", result)
			}
		})
	}
}
