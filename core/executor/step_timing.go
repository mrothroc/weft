package executor

import (
	"context"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

// StepTimingRecord is one observed run step. StartedAt and FinishedAt are
// canonical timefmt strings so byte ordering is chronological ordering.
type StepTimingRecord struct {
	SchemaVersion int    `json:"schema_version"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	Stage         string `json:"stage,omitempty"`
	Visit         uint64 `json:"visit,omitempty"`
	GateName      string `json:"gate_name,omitempty"`
	FromState     string `json:"from_state,omitempty"`
	ToState       string `json:"to_state,omitempty"`
	Attempt       int    `json:"attempt,omitempty"`
	StartedAt     string `json:"started_at"`
	FinishedAt    string `json:"finished_at"`
}

// StepTimingRecorder acknowledges durable recording of one step timing.
type StepTimingRecorder interface {
	RecordStepTiming(ctx context.Context, record StepTimingRecord) error
}

type stepTimingRecorderKey struct{}

// WithStepTimingRecorder attaches the optional host journal port. Step timing
// is diagnostic telemetry, so absence or refusal never blocks execution.
func WithStepTimingRecorder(ctx context.Context, recorder StepTimingRecorder) context.Context {
	if recorder == nil {
		return ctx
	}
	return context.WithValue(ctx, stepTimingRecorderKey{}, recorder)
}

func stepTimingRecorderFromContext(ctx context.Context) StepTimingRecorder {
	recorder, _ := ctx.Value(stepTimingRecorderKey{}).(StepTimingRecorder)
	return recorder
}

// RecordStepTiming records the observed timing through the optional journal
// port. Unlike gate evaluations it is diagnostic telemetry, never authority.
func RecordStepTiming(ctx context.Context, name, kind, stage string, visit uint64, started, finished time.Time) {
	emitStepTiming(ctx, StepTimingRecord{Name: name, Kind: kind, Stage: stage, Visit: visit}, started, finished)
}

// RecordGateStepTiming records one gate evaluation step, including the route
// and attempt needed to pair it with the existing gate-evaluation audit.
func RecordGateStepTiming(ctx context.Context, gateName, from, to string, attempt int, started, finished time.Time) {
	emitStepTiming(ctx, StepTimingRecord{
		Name: gateName, Kind: "gate", GateName: gateName, FromState: from, ToState: to, Attempt: attempt,
	}, started, finished)
}

func emitStepTiming(ctx context.Context, record StepTimingRecord, started, finished time.Time) {
	if finished.Before(started) {
		finished = started
	}
	record.SchemaVersion = 1
	record.StartedAt = timefmt.Format(started)
	record.FinishedAt = timefmt.Format(finished)
	if recorder := stepTimingRecorderFromContext(ctx); recorder != nil {
		_ = recorder.RecordStepTiming(ctx, record)
	}
}
