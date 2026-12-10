package scheduler

import "context"

// Throttle limits concurrency using buffered channels as semaphores.
// It enforces both a global limit and optional per-executor-type limits.
type Throttle struct {
	global  chan struct{}            // buffered channel as global semaphore
	perType map[string]chan struct{} // per-executor-type semaphores
}

// NewThrottle creates a Throttle with the given global concurrency limit and
// optional per-executor-type limits. A zero or negative globalLimit is treated
// as 1. Per-type limits that exceed the global limit are clamped.
func NewThrottle(globalLimit int, perTypeLimits map[string]int) *Throttle {
	if globalLimit < 1 {
		globalLimit = 1
	}

	global := make(chan struct{}, globalLimit)
	for i := 0; i < globalLimit; i++ {
		global <- struct{}{}
	}

	perType := make(map[string]chan struct{}, len(perTypeLimits))
	for typ, limit := range perTypeLimits {
		if limit < 1 {
			limit = 1
		}
		if limit > globalLimit {
			limit = globalLimit
		}
		ch := make(chan struct{}, limit)
		for i := 0; i < limit; i++ {
			ch <- struct{}{}
		}
		perType[typ] = ch
	}

	return &Throttle{
		global:  global,
		perType: perType,
	}
}

// Acquire blocks until a concurrency slot is available for the given executor
// type, or until ctx is cancelled. It acquires the per-type semaphore first
// (if one exists), then the global semaphore. If the global acquire fails
// after the per-type was acquired, the per-type slot is released.
//
// An empty executorType skips per-type limiting.
func (t *Throttle) Acquire(ctx context.Context, executorType string) error {
	typeCh, hasType := t.perType[executorType]

	// Step 1: acquire per-type slot if applicable.
	if hasType {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-typeCh:
			// got per-type slot
		}
	}

	// Step 2: acquire global slot.
	select {
	case <-ctx.Done():
		// Return per-type slot if we took one.
		if hasType {
			typeCh <- struct{}{}
		}
		return ctx.Err()
	case <-t.global:
		return nil
	}
}

// Release returns one concurrency slot. If executorType has a per-type limit,
// both the per-type and global slots are released.
func (t *Throttle) Release(executorType string) {
	t.global <- struct{}{}
	if ch, ok := t.perType[executorType]; ok {
		ch <- struct{}{}
	}
}

// Available returns the number of currently available global concurrency slots.
func (t *Throttle) Available() int {
	return len(t.global)
}

// AvailableForType returns the number of available slots for the given executor
// type. If no per-type limit is configured, it returns the global availability.
func (t *Throttle) AvailableForType(executorType string) int {
	if ch, ok := t.perType[executorType]; ok {
		return len(ch)
	}
	return len(t.global)
}
