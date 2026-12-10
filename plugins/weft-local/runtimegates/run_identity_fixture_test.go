package runtimegates_test

import (
	"github.com/google/uuid"
	"time"
	"wefthq.dev/weft/core/executor"
)

// fixtureRun constructs explicit positive acquisition facts; it never repairs a lease.
func fixtureRun(token, generation string) executor.RunBinding {
	return executor.RunBinding{RunID: uuid.NewString(), Attempt: 1, DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Placement: "pool", Lease: executor.LeaseRef{Token: token, Generation: generation}}
}
