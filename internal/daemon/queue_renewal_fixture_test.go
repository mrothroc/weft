package daemon

import (
	"context"
	"sync"
	"time"
)

// additiveQueueFixture gives queue fakes the same exact Extend contract as
// production; approximate now+TTL replies cannot acknowledge an acquisition.
// Kept: this is the reused partial renewal component, not a second Queue.
type additiveQueueFixture struct {
	mu       sync.Mutex
	expiries map[string]time.Time
}

func (f *additiveQueueFixture) remember(lease WorkLease) WorkLease {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.expiries == nil {
		f.expiries = make(map[string]time.Time)
	}
	f.expiries[lease.LeaseToken] = lease.ExpiresAt
	return lease
}
func (f *additiveQueueFixture) extend(ctx context.Context, token string, by time.Duration) (time.Time, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.expiries[token]
	if !ok {
		return time.Time{}, ErrLeaseUnknown
	}
	e = e.Add(by)
	f.expiries[token] = e
	return e, nil
}
