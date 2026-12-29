//go:build darwin || linux

package clifixture

import (
	"context"
	"fmt"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
)

type TaskLifecycle struct{ dispatch.DispatchLifecycle }

func (TaskLifecycle) Get(context.Context, string) (*dispatch.DispatchTask, error) {
	return &dispatch.DispatchTask{ID: "task", Status: "opaque-status"}, nil
}

type ForegroundInvoker struct{ Service *dispatch.Service }

func (*ForegroundInvoker) DispatchTask(context.Context, mcp.DispatchParams) (string, error) {
	return "", fmt.Errorf("foreground request reached pool")
}

func (i *ForegroundInvoker) ForegroundDispatchService(func(executor.EventSink) executor.EventSink) *dispatch.Service {
	return i.Service
}

type DiagnosticPolicy struct{ TaskLifecycle }

func (DiagnosticPolicy) ResolveWorkflowStartState(_ context.Context, r dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	return dispatch.WorkflowStartStateAnswer{StartState: "first", ProcessName: "cli-fixture", Source: "recorded_state"}, nil
}
