// Package dispatcherrors owns shared host dispatch refusal classifications.
package dispatcherrors

import "errors"

// ErrAtomicResolutionUnavailable keeps callers from falling back to two writes.
var ErrAtomicResolutionUnavailable = errors.New("atomic escalation settlement is required")

// ErrNamespace holds a submission when its durable provider dedup namespace changes or is missing.
var ErrNamespace = errors.New("dedup namespace changed or missing; submission held")
