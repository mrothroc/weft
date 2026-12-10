package execproc

import (
	"context"
	"errors"
	"time"
)

// ProcessCensusSnapshot is immutable native evidence projected for one scope.
// Projection must refuse a scope whose required identities were not covered.
type ProcessCensusSnapshot interface {
	Census(context.Context, ProcessCensusScope) ([]ProcessIdentity, error)
}

// ProcessCensusSource acquires one complete table for all supplied scopes.
type ProcessCensusSource interface {
	Snapshot(context.Context, []ProcessCensusScope) (ProcessCensusSnapshot, error)
}

// ErrCensusScopeStale requests fresh coverage, never retirement from omission.
var ErrCensusScopeStale = errors.New("process census scope needs fresh coverage")

type censusTimer interface{ Stop() bool }
type censusClock interface {
	Now() time.Time
	AfterFunc(time.Duration, func()) censusTimer
}
type wallCensusClock struct{}

func (wallCensusClock) Now() time.Time                                  { return time.Now() }
func (wallCensusClock) AfterFunc(d time.Duration, f func()) censusTimer { return time.AfterFunc(d, f) }
