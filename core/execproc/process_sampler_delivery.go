package execproc

import (
	"context"
	"errors"
)

// samplerEvent records bounded lifecycle evidence without diagnostic I/O on the
// subscriber shutdown path. It reports whether this is the first occurrence.
func (t *observedCommand) samplerEvent(kind, detail string, uncertain bool) bool {
	t.mu.Lock()
	first := t.issues["sampler_"+kind].count == 0
	t.recordIssue("sampler_"+kind, detail)
	if uncertain {
		t.unknown = true
		t.restartFastLocked()
	}
	t.mu.Unlock()
	return first
}

func (sub *censusSubscription) run() {
	var last uint64
	for {
		select {
		case <-sub.ctx.Done():
			return
		case d := <-sub.mailbox:
			sub.apply(d, &last)
			sub.pending.Add(-1)
		}
	}
}

func boundedProjection(ctx context.Context, snapshot ProcessCensusSnapshot, scope ProcessCensusScope) ([]ProcessIdentity, error) {
	type result struct {
		rows []ProcessIdentity
		err  error
	}
	ch := make(chan result, 1)
	go func() { rows, err := snapshot.Census(ctx, scope); ch <- result{rows, err} }()
	select {
	case r := <-ch:
		return r.rows, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (sub *censusSubscription) apply(d censusDelivery, last *uint64) {
	t := sub.tracked
	if !sub.active.Load() || sub.ctx.Err() != nil || d.sequence <= *last {
		t.samplerEvent("stale_result", "cancelled or non-increasing delivery rejected", false)
		return
	}
	*last = d.sequence
	rows, err := []ProcessIdentity(nil), d.err
	if err == nil && d.snapshot == nil {
		err = errors.New("process census source returned no snapshot")
	}
	if err == nil {
		rows, err = boundedProjection(sub.ctx, d.snapshot, t.censusScope())
	}
	if sub.ctx.Err() != nil || !sub.active.Load() {
		t.samplerEvent("stale_result", "projection returned after subscription fencing", false)
		return
	}
	if errors.Is(err, ErrCensusScopeStale) {
		t.samplerEvent("stale_result", "snapshot did not cover current retained identities", false)
		// Refresh on the fast cadence, without accepting absence or classifying a
		// missing coverage result as a native census outage.
		t.mu.Lock()
		t.restartFastLocked()
		t.mu.Unlock()
	} else if err != nil {
		t.recordSampleFailure("periodic_sample", err)
	} else {
		_, _ = t.acceptSample(sub.ctx, rows)
	}
	sub.update()
}
