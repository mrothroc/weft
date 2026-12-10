package mcp

import (
	"context"

	"wefthq.dev/weft/internal/daemon/dispatch"
)

type WorkSessionBegin = dispatch.WorkSessionBegin
type WorkSessionRecord = dispatch.WorkSessionRecord
type WorkSessionBeginner = dispatch.WorkSessionBeginner
type PrimerRef = dispatch.PrimerRef
type PrerequisiteResult = dispatch.PrerequisiteResult
type PrerequisitePolicyFunc = dispatch.PrerequisitePolicyFunc
type DispatchTask = dispatch.DispatchTask
type DispatchLifecycle = dispatch.DispatchLifecycle

const (
	WorkSessionStatusEnded     = dispatch.WorkSessionStatusEnded
	WorkSessionStatusAbandoned = dispatch.WorkSessionStatusAbandoned
)

func beginSessionIfAvailable(ctx context.Context, b WorkSessionBeginner, p WorkSessionBegin) (*WorkSessionRecord, error) {
	return dispatch.BeginSessionIfAvailable(ctx, b, p)
}

func endSessionIfAvailable(ctx context.Context, b WorkSessionBeginner, sessionID string, status string) {
	dispatch.EndSessionIfAvailable(ctx, b, sessionID, status)
}
