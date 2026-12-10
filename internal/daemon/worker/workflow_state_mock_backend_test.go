package worker

import "context"

func (*mockBackend) EnterWorkflowState(context.Context, string, string, string) error { return nil }
