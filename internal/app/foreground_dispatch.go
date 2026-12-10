package app

import (
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

// ForegroundDispatchService exposes the same composition used by MCP without
// converting its typed outcome or error to transport text.
func (a *App) ForegroundDispatchService(wrap func(executor.EventSink) executor.EventSink) *dispatch.Service {
	tool := a.DaemonTool()
	if tool == nil {
		return nil
	}
	return tool.ForegroundDispatchService(wrap)
}
