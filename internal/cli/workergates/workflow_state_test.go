package workergates

import "context"

// Gate-disposition tests accept entry independently of their gate outcome.
func (*dispositionReporter) EnterWorkflowState(context.Context, string, string, string) error {
	return nil
}
