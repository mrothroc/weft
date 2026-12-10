// Package worker defines pluggable worker-facing interfaces for remote
// task execution. This is a public package so external plugins
// can import and implement them. The core worker loop in
// internal/daemon/worker/ consumes these abstractions.
package worker

import (
	"context"

	"wefthq.dev/weft/core/executor"
)

// EngineFactory creates a RuntimeEngine by name. Used by WorkflowRunner
// and worker loops to instantiate engines for task execution.
type EngineFactory func(engineName string) (executor.RuntimeEngine, error)

// TaskLeaser abstracts task leasing from a scheduler.
type TaskLeaser interface {
	// LeaseTask polls for an available task. Returns a TaskLease on success
	// or executor.ErrNoTasks when the queue is empty.
	LeaseTask(ctx context.Context) (*executor.TaskLease, error)
}

// WorkerLifecycle abstracts worker registration, heartbeats, and shutdown.
type WorkerLifecycle interface {
	// Register announces a worker to the task coordinator. The worker declares
	// its capabilities (supported engines, labels, concurrency). It returns a
	// RegisterResponse with the assigned heartbeat interval.
	Register(ctx context.Context, identity WorkerIdentity) (RegisterResponse, error)

	// Heartbeat signals liveness. Must be called at the interval specified
	// by RegisterResponse.HeartbeatInterval.
	Heartbeat(ctx context.Context) (HeartbeatResponse, error)

	// Close releases any resources held by the backend (HTTP clients,
	// connections, etc.).
	Close() error
}

// LeaseLossReporter confirms execution-specific cleanup after a lease loss.
// It is optional bookkeeping, never an ordinary Fail or task lifecycle write.
// Implementations must honor context deadlines and accept idempotent retries
// of the same acquisition.
type LeaseLossReporter interface {
	ReportLeaseLoss(context.Context, executor.LeaseLoss) error
}
