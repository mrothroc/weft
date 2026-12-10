// Package model — work-session types (public proxy, see task.go).

package model

import (
	internalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

type WorkSessionStatus = internalmodel.WorkSessionStatus
type WorkSession = internalmodel.WorkSession
type BeginWorkSession = internalmodel.BeginWorkSession
type EndWorkSession = internalmodel.EndWorkSession

const (
	WorkSessionStatusActive    = internalmodel.WorkSessionStatusActive
	WorkSessionStatusEnded     = internalmodel.WorkSessionStatusEnded
	WorkSessionStatusAbandoned = internalmodel.WorkSessionStatusAbandoned
	WorkSessionStatusRevoked   = internalmodel.WorkSessionStatusRevoked
	WorkSessionStatusCancelled = internalmodel.WorkSessionStatusCancelled
)
