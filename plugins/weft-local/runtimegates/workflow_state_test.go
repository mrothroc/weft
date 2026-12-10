package runtimegates_test

import "context"

func (*verifWorkflowBackend) EnterWorkflowState(context.Context, string, string, string) error {
	return nil
}
