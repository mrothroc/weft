package integration

import "context"

// The dehydration fixture acknowledges entry; it is not a plugin lifecycle model.
func (*dehydratingTaskSource) EnterWorkflowState(context.Context, string, string, string) error {
	return nil
}
