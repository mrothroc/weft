package cli

import (
	"context"
	"time"
	"wefthq.dev/weft/core/executor"
)

// Positive provider doubles explicitly implement the required contract.
func (q *fifoQueue) ValidateRunContract(ctx context.Context) error {
	return q.client.ValidateRunContract(ctx)
}

func wireRun(token string) executor.RunBinding {
	return executor.RunBinding{RunID: "fixture-run", Attempt: 1, DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Placement: "pool", Lease: executor.LeaseRef{Token: token, Generation: "grant"}}
}
