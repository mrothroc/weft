package weftlocal

import (
	"context"
)

type pingParams struct {
	Message string `json:"message"`
}

func (p *Plugin) registerPingHandlers() {
	registerHandler(p, "ping", "status", "ping", func(_ context.Context, req pingParams) (HandlerResult, error) {
		return result(map[string]any{"status": "ok"}), nil
	})
	registerHandler(p, "ping", "echo", "ping", func(_ context.Context, req pingParams) (HandlerResult, error) {
		return result(map[string]any{"message": req.Message}), nil
	})
}
