package storage

import "context"

// DispatchSessionExecutionValidator checks transferred ownership under the
// caller's writer and the current exact queued grant before session mutation.
type DispatchSessionExecutionValidator interface {
	ValidateDispatchSessionExecution(context.Context, string, string, string, map[string]string) error
}
