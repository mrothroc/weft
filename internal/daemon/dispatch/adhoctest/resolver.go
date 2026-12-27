//go:build unix

package adhoctest

import (
	"context"

	"wefthq.dev/weft/internal/daemon/dispatch"
)

type StartResolver func(context.Context, dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error)

func (f StartResolver) ResolveWorkflowStartState(ctx context.Context, req dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	return f(ctx, req)
}
