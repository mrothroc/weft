package worker

import "context"

// These workflow fixtures explicitly acknowledge entry; they do not model plugin policy.
func (*wfMockBackend) EnterWorkflowState(context.Context, string, string, string) error { return nil }
func (*e2eBackend) EnterWorkflowState(context.Context, string, string, string) error    { return nil }
