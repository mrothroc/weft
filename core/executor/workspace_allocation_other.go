//go:build !linux && !darwin

package executor

import (
	"context"
	"errors"
)

func privateDirectoryID(string) (string, error) {
	return "", errors.New("private repository identity unavailable")
}

func MeasureWorkspaceAllocation(context.Context, string, int) (int64, bool) { return 0, false }
