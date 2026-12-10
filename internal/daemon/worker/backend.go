// Package worker provides the core worker loop for remote task execution.
// Split worker backend contracts are defined in core/worker (public,
// importable by external plugins). This package re-exports them for internal
// convenience.
package worker

import coreworker "wefthq.dev/weft/core/worker"

// Re-export core/worker types for internal use.
type (
	EngineFactory   = coreworker.EngineFactory
	TaskLeaser      = coreworker.TaskLeaser
	WorkerLifecycle = coreworker.WorkerLifecycle
)
