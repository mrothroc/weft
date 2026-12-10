package pluginruntime

import (
	"context"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

type protocolTaskCreator struct {
	router *plugin.ComponentRouter
}

// NewProtocolTaskCreator returns an mcp.TaskCreator backed by the active
// plugin's daemon task_create method.
func NewProtocolTaskCreator(router *plugin.ComponentRouter) mcp.TaskCreator {
	if router == nil {
		return nil
	}
	return &protocolTaskCreator{router: router}
}

func (p *protocolTaskCreator) CreateTask(ctx context.Context, projectID, title, description, priority string) (string, error) {
	var out daemon.TaskCreateResult
	if err := routeDaemon(ctx, p.router, daemon.MethodTaskCreate, daemon.TaskCreateParams{
		ContainerID: projectID,
		Title:       title,
		Description: description,
		Priority:    priority,
	}, &out); err != nil {
		return "", err
	}
	return out.TaskID, nil
}

var _ mcp.TaskCreator = (*protocolTaskCreator)(nil)
