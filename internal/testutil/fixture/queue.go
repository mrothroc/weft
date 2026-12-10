package fixture

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

var (
	ErrNoWork    = errors.New("no work available")
	ErrLeaseGone = errors.New("lease unknown")
)

type WorkItem struct {
	Key        string            `json:"key"`
	LeaseToken string            `json:"lease_token"`
	Widget     Widget            `json:"widget"`
	Attempt    int               `json:"attempt"`
	Metadata   map[string]string `json:"metadata,omitempty"`
}

type QueueProvider struct {
	mu       sync.Mutex
	ready    []Widget
	held     map[string]WorkItem
	done     map[string]WorkItem
	failed   map[string]string
	attempts map[string]int
	expires  map[string]time.Time
	seq      int
}

func NewQueueProvider(seed ...Widget) *QueueProvider {
	q := &QueueProvider{
		held:     make(map[string]WorkItem),
		done:     make(map[string]WorkItem),
		failed:   make(map[string]string),
		attempts: make(map[string]int),
		expires:  make(map[string]time.Time),
	}
	q.ready = append(q.ready, seed...)
	return q
}

func (q *QueueProvider) Add(ctx context.Context, widget Widget) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.ready = append(q.ready, widget)
	return nil
}

func (q *QueueProvider) Lease(ctx context.Context) (WorkItem, error) {
	return q.LeaseWindow(ctx, nil)
}

// LeaseWindow leases the first ready widget whose ID is in `ids` (or any
// when ids is empty). Exposed so the daemonqueue subpackage adapter can
// implement daemon.Queue without dragging the daemon import into the
// fixture package itself.
func (q *QueueProvider) LeaseWindow(ctx context.Context, ids []string) (WorkItem, error) {
	if err := ctx.Err(); err != nil {
		return WorkItem{}, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.ready) == 0 {
		return WorkItem{}, ErrNoWork
	}
	index := 0
	if len(ids) > 0 {
		allowed := make(map[string]struct{}, len(ids))
		for _, id := range ids {
			allowed[id] = struct{}{}
		}
		index = -1
		for i, widget := range q.ready {
			if _, ok := allowed[widget.ID]; ok {
				index = i
				break
			}
		}
		if index < 0 {
			return WorkItem{}, ErrNoWork
		}
	}
	widget := q.ready[index]
	q.ready = append(q.ready[:index], q.ready[index+1:]...)
	q.seq++
	q.attempts[widget.ID]++
	item := WorkItem{
		Key:        widget.ID,
		LeaseToken: fmt.Sprintf("lease-%d", q.seq),
		Widget:     widget,
		Attempt:    q.attempts[widget.ID],
		Metadata:   map[string]string{"kind": EntityKindWidget},
	}
	q.held[item.LeaseToken] = item
	q.expires[item.LeaseToken] = time.Now().Add(time.Minute)
	return item, nil
}

func (q *QueueProvider) Ack(ctx context.Context, leaseToken string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	item, ok := q.held[leaseToken]
	if !ok {
		return ErrLeaseGone
	}
	delete(q.held, leaseToken)
	delete(q.expires, leaseToken)
	q.done[item.Key] = item
	return nil
}

func (q *QueueProvider) Fail(ctx context.Context, leaseToken, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	item, ok := q.held[leaseToken]
	if !ok {
		return ErrLeaseGone
	}
	delete(q.held, leaseToken)
	delete(q.expires, leaseToken)
	q.failed[item.Key] = reason
	return nil
}

func (q *QueueProvider) Nack(ctx context.Context, leaseToken, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	item, ok := q.held[leaseToken]
	if !ok {
		return ErrLeaseGone
	}
	delete(q.held, leaseToken)
	delete(q.expires, leaseToken)
	q.ready = append(q.ready, item.Widget)
	return nil
}

// Extend advances the deadline for a held lease by `by` and returns the
// new deadline. Returns ErrLeaseGone if the lease is unknown.
func (q *QueueProvider) Extend(ctx context.Context, leaseToken string, by time.Duration) (time.Time, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, ok := q.held[leaseToken]; !ok {
		return time.Time{}, ErrLeaseGone
	}
	next := q.expires[leaseToken].Add(by)
	q.expires[leaseToken] = next
	return next, nil
}

func (q *QueueProvider) Done(key string) (WorkItem, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	item, ok := q.done[key]
	return item, ok
}

func (q *QueueProvider) Failure(key string) (string, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	reason, ok := q.failed[key]
	return reason, ok
}

// Deadline returns the current expiry for a held lease (zero time when
// the lease is not currently held).
func (q *QueueProvider) Deadline(leaseToken string) time.Time {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.expires[leaseToken]
}
