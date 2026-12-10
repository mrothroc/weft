//go:build !linux && !darwin

package executor

import "context"

func MeasureWorkspaceAllocation(context.Context, string, int) (int64, bool) { return 0, false }
