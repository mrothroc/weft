// Package verificationbudget owns the executable plan limits shared by
// weft-local's catalog generator, policy compiler and command runner.
package verificationbudget

import (
	"context"
	"time"
)

type startKey struct{}

// WithStart includes root admission and prerequisite checks in the same plan.
func WithStart(ctx context.Context) context.Context {
	return context.WithValue(ctx, startKey{}, time.Now())
}

// Start returns the original admission time, or now for direct gate calls.
func Start(ctx context.Context) time.Time {
	if t, ok := ctx.Value(startKey{}).(time.Time); ok {
		return t
	}
	return time.Now()
}

const (
	Command = 5 * time.Minute
	MaxTest = 20 * time.Minute
	// Initial and final policy checks, plus root admission, probes and cleanup.
	Overhead = 3 * Command
	// Build, selection, base checkout, base package lookup.
	GoFixed     = Overhead + 4*Command
	Maximum     = GoFixed + 2*MaxTest
	MaxCommands = int((Maximum - Overhead) / Command)
)

// Duration is for a validated policy. Unconfigured Go test durations can
// reach the adaptive cap independently on the candidate and on the base.
func Duration(commands int, test time.Duration) time.Duration {
	if commands > 0 {
		return Overhead + time.Duration(commands)*Command
	}
	if test == 0 {
		test = MaxTest
	}
	return GoFixed + 2*test
}
