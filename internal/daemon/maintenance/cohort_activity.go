package maintenance

import "context"

// cohortActivity belongs only to the process that enrolled the lease. No index
// record can reconstruct it; unfinished durable records remain possibly busy.
type cohortActivity struct {
	gate            chan struct{}
	inFlight        uint64
	closing         bool
	finished        bool
	poison          error
	needsDurability bool
}

func newCohortActivity() *cohortActivity {
	return &cohortActivity{gate: make(chan struct{}, 1)}
}

func (a *cohortActivity) lock(ctx context.Context) error {
	if a == nil {
		return refuse("", "local cohort evidence unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case a.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *cohortActivity) unlock() { <-a.gate }
