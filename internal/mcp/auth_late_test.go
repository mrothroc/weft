package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/auth"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

type lateTokenClient struct {
	*testAuthClient
	expire       func()
	calls        int
	browserCalls int
}

func (c *lateTokenClient) Login(context.Context, io.Writer) (*auth.Session, error) {
	c.browserCalls++
	return nil, fmt.Errorf("noninteractive browser login must not be called")
}

func (c *lateTokenClient) LoginWithToken(context.Context, string, ...string) (*auth.Session, error) {
	c.calls++
	if c.expire != nil {
		c.expire()
	}
	return &auth.Session{Email: "actual@example.test", IDToken: "actual-token"}, nil
}

type lateTokenTransport struct {
	*authTransport
	expire func()
}

func (t *lateTokenTransport) Send(ctx context.Context, r *plugin.Request) (*plugin.Response, error) {
	resp, err := t.authTransport.Send(ctx, r)
	if t.expire != nil {
		t.expire()
	}
	return resp, err
}

func TestAuthLateTokenSuccessSkipsRefresh(t *testing.T) {
	for _, route := range []string{"component", "client"} {
		for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
			t.Run(route+"/"+cause.Error(), func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if cause == context.DeadlineExceeded {
					// The fixture returns a completed login even after its deadline.
					// A past deadline needs no platform-specific clock or wait.
					var stop context.CancelFunc
					ctx, stop = context.WithDeadline(ctx, time.Time{})
					defer stop()
				}
				expire := cancel
				client := &lateTokenClient{testAuthClient: newTestClient(), expire: expire}
				tool := mcp.NewAuthTool(client, "", testResolved("basic"))
				if route == "component" {
					raw, _ := json.Marshal(auth.Session{Email: "actual@example.test", IDToken: "actual-token"})
					transport := &lateTokenTransport{authTransport: &authTransport{results: map[string]json.RawMessage{"login": raw}}, expire: expire}
					tool.SetComponentRouter(newTestRouter(t, transport))
				}
				refreshes := 0
				tool.SetOnLoginSuccess(func() error { refreshes++; return nil })
				result := callAuthToolWithContext(t, ctx, tool, map[string]any{"action": "login", "token": "input-token"})
				if ctx.Err() != cause {
					t.Fatalf("context error = %v, want %v", ctx.Err(), cause)
				}
				text := authResultText(t, result)
				if result.IsError || !strings.Contains(text, "actual@example.test") {
					t.Fatalf("actual authentication success lost: %s", text)
				}
				if refreshes != 0 || !strings.Contains(text, "refresh was skipped") || strings.Contains(text, "New tools are now available") {
					t.Fatalf("late auth started refresh or misreported tools: calls=%d text=%s", refreshes, text)
				}
			})
		}
	}
}

func TestAuthNoninteractiveRefusalDoesNotLogin(t *testing.T) {
	for _, route := range []string{"component", "client"} {
		t.Run(route, func(t *testing.T) {
			client := &lateTokenClient{testAuthClient: newTestClient()}
			tool := mcp.NewAuthTool(client, "", testResolved("basic"))
			transport := &authTransport{}
			if route == "component" {
				tool.SetComponentRouter(newTestRouter(t, transport))
			}
			refreshes := 0
			tool.SetOnLoginSuccess(func() error { refreshes++; return nil })
			result := callAuthTool(t, tool, map[string]any{"action": "login"})
			if !result.IsError || client.calls != 0 || client.browserCalls != 0 || len(transport.requests) != 0 || refreshes != 0 {
				t.Fatalf("noninteractive refusal attempted login: %s", authResultText(t, result))
			}
		})
	}
}
