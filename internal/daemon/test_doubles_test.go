package daemon

import (
	"context"
	"sync"
	"time"
)

type testQueue struct {
	testQueueConfig
	renewals additiveQueueFixture
	mu       sync.Mutex
	ready    []WorkItem
	held     map[string]WorkItem
	attempts map[string]int
	calls    []queueCall
	acked    chan string
	failedCh chan string
}

type testQueueConfig struct {
	Items                             []WorkItem
	Token                             func(WorkItem, int) string
	Now                               func() time.Time
	LeaseDuration                     time.Duration
	AckPolicy, FailPolicy, NackPolicy settlementPolicy
	LeaseFn                           func(context.Context, FrontierWindow) (WorkLease, error)
	AckFn, FailFn, NackFn             func(context.Context, queueCall) error
	ExtendFn                          func(context.Context, string, time.Duration) (time.Time, error)
}

type settlementPolicy struct{ RequireHeld, RemoveHeld, Requeue bool }
type queueCall struct {
	Operation     string
	Ordinal       int
	Token, Reason string
	Window        FrontierWindow
	By            time.Duration
}

var _ Queue = (*testQueue)(nil)

func copyTestItem(item WorkItem) WorkItem {
	item.Payload = append([]byte(nil), item.Payload...)
	if item.Metadata != nil {
		metadata := make(map[string]string, len(item.Metadata))
		for k, v := range item.Metadata {
			metadata[k] = v
		}
		item.Metadata = metadata
	}
	return item
}

func newTestQueue(cfg testQueueConfig) *testQueue {
	q := &testQueue{testQueueConfig: cfg, held: make(map[string]WorkItem), attempts: make(map[string]int), failedCh: make(chan string, 4)}
	for _, item := range cfg.Items {
		q.ready = append(q.ready, copyTestItem(item))
	}
	if q.Now == nil {
		q.Now = time.Now
	}
	if q.LeaseDuration == 0 {
		q.LeaseDuration = time.Minute
	}
	if q.Token == nil {
		q.Token = func(item WorkItem, _ int) string { return "token-" + item.Key }
	}
	return q
}

func (q *testQueue) record(ctx context.Context, c queueCall) queueCall {
	q.mu.Lock()
	defer q.mu.Unlock()
	c.Ordinal = 1
	for _, old := range q.calls {
		if old.Operation == c.Operation {
			c.Ordinal++
		}
	}
	c.Window.IDs = append([]string(nil), c.Window.IDs...)
	q.calls = append(q.calls, c)
	return c
}
func (q *testQueue) Lease(ctx context.Context, window FrontierWindow) (WorkLease, error) {
	q.record(ctx, queueCall{Operation: "lease", Window: window})
	if q.LeaseFn != nil {
		lease, err := q.LeaseFn(ctx, window)
		if err == nil {
			q.renewals.remember(lease)
		}
		return lease, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.ready) == 0 {
		return WorkLease{}, ErrNoWork
	}
	item := q.ready[0]
	q.ready = q.ready[1:]
	q.attempts[item.Key]++
	attempt := q.attempts[item.Key]
	token := q.Token(item, attempt)
	q.held[token] = item
	return q.renewals.remember(WorkLease{LeaseToken: token, Item: copyTestItem(item), Attempt: attempt, ExpiresAt: q.Now().Add(q.LeaseDuration)}), nil
}
func (q *testQueue) Ack(ctx context.Context, token string) error {
	return q.settle(ctx, "ack", token, "", q.AckPolicy, q.AckFn)
}
func (q *testQueue) Fail(ctx context.Context, token, reason string) error {
	return q.settle(ctx, "fail", token, reason, q.FailPolicy, q.FailFn)
}
func (q *testQueue) Nack(ctx context.Context, token, reason string) error {
	return q.settle(ctx, "nack", token, reason, q.NackPolicy, q.NackFn)
}
func (q *testQueue) settle(ctx context.Context, op, token, reason string, policy settlementPolicy, hook func(context.Context, queueCall) error) error {
	c := q.record(ctx, queueCall{Operation: op, Token: token, Reason: reason})
	if hook != nil {
		return hook(ctx, c)
	}
	return q.commit(c, policy, nil)
}

// Notifications happen after unlocking, including the retry Ack handshake.
func (q *testQueue) commit(c queueCall, policy settlementPolicy, requeueAs *WorkItem) error {
	q.mu.Lock()
	item, ok := q.held[c.Token]
	if policy.RequireHeld && !ok {
		q.mu.Unlock()
		return ErrLeaseUnknown
	}
	if policy.RemoveHeld {
		delete(q.held, c.Token)
	}
	if policy.Requeue {
		if requeueAs != nil {
			item = *requeueAs
		}
		q.ready = append(q.ready, copyTestItem(item))
	}
	q.mu.Unlock()
	if c.Operation == "ack" && q.acked != nil {
		q.acked <- c.Token
	}
	if c.Operation == "fail" {
		select {
		case q.failedCh <- c.Reason:
		default:
		}
	}
	return nil
}
func (q *testQueue) Extend(ctx context.Context, token string, by time.Duration) (time.Time, error) {
	q.record(ctx, queueCall{Operation: "extend", Token: token, By: by})
	if q.ExtendFn != nil {
		return q.ExtendFn(ctx, token, by)
	}
	return q.renewals.extend(ctx, token, by)
}
