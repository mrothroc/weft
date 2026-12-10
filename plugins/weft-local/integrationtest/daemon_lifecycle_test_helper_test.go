package integrationtest

import (
	"context"

	"wefthq.dev/weft/internal/mcp"
	pluginmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
)

type testDispatchLifecycle struct {
	svc *pluginservice.TaskService
}

func newTestDispatchLifecycle(svc *pluginservice.TaskService) mcp.DispatchLifecycle {
	if svc == nil {
		return nil
	}
	return &testDispatchLifecycle{svc: svc}
}

func (l *testDispatchLifecycle) Get(ctx context.Context, taskID string) (*mcp.DispatchTask, error) {
	task, err := l.svc.Get(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, nil
	}
	return &mcp.DispatchTask{
		ID:        task.ID,
		Title:     task.Title,
		Status:    string(task.Status),
		ProjectID: task.ProjectID,
		ReleaseID: task.ReleaseID,
	}, nil
}

func (l *testDispatchLifecycle) ProjectProcessNameForTask(ctx context.Context, taskID string) (string, error) {
	return l.svc.ProjectProcessNameForTask(ctx, taskID)
}

func (l *testDispatchLifecycle) ReopenForRedispatch(ctx context.Context, taskID, reason, claimant string) error {
	_, err := l.svc.TransitionTask(ctx, taskID, pluginservice.TaskTransitionCommand{Status: pluginmodel.TaskStatusInProgress, Reason: reason, Force: true, ClaimedBy: claimant})
	return err
}

func (l *testDispatchLifecycle) RestoreEscalated(ctx context.Context, taskID, reason string) error {
	_, err := l.svc.TransitionTaskAndClearClaim(ctx, taskID, pluginservice.TaskClearClaimCommand{Status: pluginmodel.TaskStatusEscalated, Reason: reason, Force: true})
	return err
}

func (l *testDispatchLifecycle) EscalatedState() string {
	return string(pluginmodel.TaskStatusEscalated)
}
